package channel

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/richardcase/satchel/internal/cosignx"
	"github.com/richardcase/satchel/internal/discover"
	"github.com/richardcase/satchel/internal/ocix"
	"github.com/richardcase/satchel/internal/plan"
	"github.com/richardcase/satchel/internal/source"
	"github.com/richardcase/satchel/internal/state"
	"github.com/richardcase/satchel/internal/store"
	"github.com/richardcase/satchel/internal/target"
)

// OCI installs skills packaged into an OCI artifact: an immutable revision
// directory per digest, and a symlink per agent — the same shape Git gives a
// sha, with a registry standing in for a repository.
type OCI struct {
	linked

	store  *store.Store
	oci    ocix.OCI
	cosign cosignx.Cosign
}

// NewOCI returns the OCI channel backed by st, o and cs.
func NewOCI(st *store.Store, o ocix.OCI, cs cosignx.Cosign) *OCI {
	return &OCI{store: st, oci: o, cosign: cs}
}

// Ownership reports that the store holds the files and the links undo them.
func (c *OCI) Ownership() Ownership { return StoreOwned }

// ociSourceOf re-reads the source a receipt was installed from. A receipt
// records the oci:// form precisely so this round trip exists: the bare
// registry/repository:tag a registry client wants is derived from it, never the
// other way about.
func ociSourceOf(r *state.Receipt) (source.Source, error) {
	src, err := source.Parse(r.Source)
	if err != nil {
		return source.Source{}, fmt.Errorf("this receipt records %q, which cannot be parsed as an oci source: %w", r.Source, err)
	}
	return src, nil
}

// Prepare resolves the tag to a digest, verifies or checks its signature,
// extracts the revision, and narrows the skills it found to the ones the
// request asked for.
func (c *OCI) Prepare(ctx context.Context, req Request) ([]Candidate, []string, error) {
	src := req.Source

	ref := src.OCIRef(req.Ref)

	progressf(req.Progress, "fetching %s...\n", ref)
	digest, err := c.oci.Resolve(ctx, ref)
	if err != nil {
		return nil, nil, err
	}

	warnings, err := c.checkSignature(ctx, src, digest, req.VerifyKey, req.VerifyIdentity, req.VerifyIssuer)
	if err != nil {
		return nil, nil, err
	}

	// Pulled by the digest just verified, not the tag: a tag that moved
	// between Resolve and here must not land different bytes under the path
	// named for the digest a signature vouched for.
	revRoot, err := c.store.EnsureOCI(ctx, c.oci, src.Slug(), src.OCIDigestRef(digest), digest)
	if err != nil {
		return nil, nil, err
	}
	// An artifact holds a tree of skills exactly as a repository does, so a
	// subpath narrows it the same way — which is also what lets a manifest
	// name one skill out of an artifact that ships several.
	revPath, err := store.Join(revRoot, src.Subpath)
	if err != nil {
		return nil, nil, fmt.Errorf("refusing to install: %w", err)
	}

	found, err := discover.Walk(revPath)
	if err != nil {
		return nil, nil, err
	}
	if len(found) == 0 {
		return nil, nil, fmt.Errorf("%s: %w", revPath, discover.ErrNoSkill)
	}
	found = discover.Decorate(revPath, found)

	available, err := groupSkills(found, src.DefaultName())
	if err != nil {
		return nil, nil, err
	}

	chosen, err := narrow(available, req)
	if err != nil {
		var amb *Ambiguous
		if errors.As(err, &amb) {
			amb.Header = fmt.Sprintf("skills in %s:", src.OCISource(req.Ref))
			amb.Meta = discover.PluginMeta(revPath)
			amb.Available = brief(available)
			amb.Resolved = digest
		}
		return nil, nil, err
	}

	cands, err := toCandidates(chosen, revRoot, src.Subpath, digest, true)
	warnings = append(warnings, copyNotes(chosen, req.Targets)...)
	warnings = append(warnings, agentWarnings(chosen, req.Targets)...)
	return cands, warnings, err
}

// checkSignature verifies the image at digest against req.VerifyKey when one
// was given, or against req.VerifyIdentity/req.VerifyIssuer as a keyless
// verification when no key was given but an identity was, failing closed on
// a bad signature before anything is extracted. With neither given, it
// checks only whether the image is signed at all, and returns a warning
// rather than an error when it is — an install must not silently skip a
// check that was actually available.
//
// A failure to tell whether the image is signed (cosign missing, a
// transient registry error) is not itself an error: whether the image is
// signed is genuinely unknown, so the install proceeds exactly as it did
// before signing existed.
func (c *OCI) checkSignature(ctx context.Context, src source.Source, digest, verifyKey, verifyIdentity, verifyIssuer string) ([]string, error) {
	digestRef := src.OCIDigestRef(digest)

	if verifyKey != "" {
		if err := c.cosign.Verify(ctx, digestRef, verifyKey); err != nil {
			return nil, fmt.Errorf("refusing to install: %w", err)
		}
		return nil, nil
	}

	if verifyIdentity != "" {
		if err := c.cosign.VerifyKeyless(ctx, digestRef, verifyIdentity, verifyIssuer); err != nil {
			return nil, fmt.Errorf("refusing to install: %w", err)
		}
		return nil, nil
	}

	signed, err := c.cosign.Signed(ctx, digestRef)
	if err != nil {
		return nil, nil
	}
	if !signed {
		return nil, nil
	}
	return []string{fmt.Sprintf("warning: %s is signed but was not verified (pass --verify-key, or --verify-identity/--verify-issuer, to verify it)", digestRef)}, nil
}

// Install links each candidate into each target and records a receipt.
func (c *OCI) Install(req Request, chosen []Candidate) (plan.Plan, []state.Receipt, []string, error) {
	var p plan.Plan
	receipts := make([]state.Receipt, 0, len(chosen))
	now := time.Now().UTC()

	tag := req.Ref
	if tag == "" {
		tag = req.Source.Tag
	}
	// The receipt records the oci:// form, not the bare ref a registry client
	// takes: it is the string source.Parse round-trips, which is what lets
	// bundle write it into a manifest and sync install from it.
	src := req.Source.OCISource(tag)

	for _, s := range chosen {
		receipt := state.Receipt{
			Name:        s.Name,
			Channel:     string(source.ChannelOCI),
			Source:      src,
			Slug:        req.Source.Slug(),
			Subpath:     s.Subpath,
			Resolved:    s.Version,
			Pinned:      req.Pin,
			RevPath:     s.Path,
			ContentHash: s.Hash,
			InstalledAt: now,
			UpdatedAt:   now,
		}
		if !req.Pin {
			receipt.Ref = tag
		}

		if err := planLinks(&p, &receipt, req.Targets, s); err != nil {
			return p, nil, nil, err
		}
		p.Add(plan.Record{Receipt: receipt})
		receipts = append(receipts, receipt)
	}
	return p, receipts, nil, nil
}

// Update re-points each receipt at the current digest of the tag it tracks.
func (c *OCI) Update(ctx context.Context, rs []*state.Receipt, o UpdateOptions) ([]Verdict, plan.Plan, error) {
	seen := map[string]resolution{}
	verdicts := make([]Verdict, 0, len(rs))

	var p plan.Plan
	now := time.Now().UTC()

	for _, r := range rs {
		v := Verdict{Name: r.Name, Channel: r.Channel, Ref: r.Ref, Current: r.Resolved, Pinned: r.Pinned}

		if r.Pinned && !o.Named {
			v.Status = StatusPinned
			verdicts = append(verdicts, v)
			continue
		}

		progressf(o.Progress, "checking %s...\n", r.Name)

		// The tag to resolve against is the one the receipt tracks, which unpin
		// --ref can have moved away from the tag its source was installed at.
		src, err := ociSourceOf(r)
		if err != nil {
			verdicts = append(verdicts, fail(v, err))
			continue
		}
		ref := src.OCIRef(r.Ref)

		got, ok := seen[ref]
		if !ok {
			got.sha, got.err = c.oci.Resolve(ctx, ref)
			seen[ref] = got
		}
		if got.err != nil {
			verdicts = append(verdicts, fail(v, got.err))
			continue
		}

		v.Latest = got.sha
		if got.sha == r.Resolved {
			v.Status = StatusCurrent
			verdicts = append(verdicts, v)
			continue
		}

		dirty, note, err := inspect(r)
		if err != nil {
			verdicts = append(verdicts, fail(v, err))
			continue
		}
		if dirty && !o.Force {
			v.Status = StatusDirty
			verdicts = append(verdicts, v)
			continue
		}
		v.Note = note

		ops, receipt, moved, err := c.relink(ctx, r, src, got.sha, o.Targets, now)
		if err != nil {
			verdicts = append(verdicts, fail(v, err))
			continue
		}
		v.Note = joinNotes(v.Note, moved)

		p.Add(ops...)
		p.Add(plan.Record{Receipt: receipt})
		v.Status = StatusUpdated
		verdicts = append(verdicts, v)
	}

	return verdicts, p, nil
}

// Settle has nothing to complete: the digest is known before the plan is
// built, and so is every path derived from it.
func (c *OCI) Settle(context.Context, []state.Receipt) ([]state.Receipt, error) {
	return nil, nil
}

// relink pulls by digest, never by the tag that produced it: a tag can move
// between when a caller resolves it and when relink runs, and re-pulling
// through it could silently land bytes for a different digest under the path
// named for this one.
func (c *OCI) relink(ctx context.Context, r *state.Receipt, src source.Source, digest string, targets []target.Target, now time.Time) ([]plan.Op, state.Receipt, string, error) {
	slug := r.Slug
	if slug == "" {
		slug = src.Slug()
	}

	revRoot, err := c.store.EnsureOCI(ctx, c.oci, slug, src.OCIDigestRef(digest), digest)
	if err != nil {
		return nil, state.Receipt{}, "", err
	}
	return rebind(revRoot, r, targets, digest, ociShortDigest(digest), now)
}

// Rollback swaps the receipt back onto the digest Previous* recorded.
//
// A skill edited through its symlink is refused unless force, the same check
// Update makes and for the same reason.
func (c *OCI) Rollback(ctx context.Context, r state.Receipt, o RollbackOptions) (plan.Plan, Verdict, error) {
	v := Verdict{Name: r.Name, Channel: r.Channel, Current: r.Resolved}

	if r.PreviousResolved == "" {
		return plan.Plan{}, v, ErrNothingToRollBackTo
	}

	dirty, note, err := inspect(&r)
	if err != nil {
		return plan.Plan{}, v, err
	}
	if dirty && !o.Force {
		v.Status = StatusDirty
		return plan.Plan{}, v, ErrEditedSinceInstall
	}
	v.Note = note

	src, err := ociSourceOf(&r)
	if err != nil {
		return plan.Plan{}, v, err
	}
	ops, receipt, moved, err := c.relink(ctx, &r, src, r.PreviousResolved, o.Targets, time.Now().UTC())
	if err != nil {
		return plan.Plan{}, v, err
	}
	v.Note = joinNotes(v.Note, moved)

	var p plan.Plan
	p.Add(ops...)
	p.Add(plan.Record{Receipt: receipt})

	v.Latest = r.PreviousResolved
	v.Status = StatusUpdated
	return p, v, nil
}

func ociShortDigest(digest string) string {
	if len(digest) > 17 {
		return digest[:17]
	}
	return digest
}
