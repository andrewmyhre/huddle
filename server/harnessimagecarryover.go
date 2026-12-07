package server

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// ReservedImageType is the one type no entry may take: CI would push it to
// huddle-go-harness-claude, the stock image's repository.
const ReservedImageType = "claude"

// imageTypeRE is a build type, as the image_type column's check holds it.
var imageTypeRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// CarryOverTypeImages is the one-time end of the image type (IMM-3109,
// release 1). Before this release a typed entry launched the digest its
// deploy built for its type (HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES) and its
// stored reference was only a fallback. Launches now read the stored
// reference alone, so each typed entry whose type the deploy names takes that
// digest as its reference, audited as a reference change, and its type is
// cleared so no later boot touches it again. A typed entry whose type the
// deploy does not name (or names with a reference that fails the catalog
// rule) keeps its type and its stored reference, and is logged.
//
// It runs once per boot after the migrations, one transaction per entry, and
// never fails the start: an error is logged and the entry is tried again at
// the next boot. It returns how many entries it carried over.
func (a *HarnessImageAPI) CarryOverTypeImages(ctx context.Context, types map[string]string) (carried int) {
	rows, err := a.store.ListHarnessImages(ctx)
	if err != nil {
		a.log.Warn("type image carry-over: read the catalog failed", zap.Error(err))
		return 0
	}
	usable := a.usableTypeImages(types)
	for _, r := range rows {
		if !r.ImageType.Valid || r.Builtin {
			continue
		}
		ref, ok := usable[r.ImageType.String]
		if !ok {
			a.log.Warn("type image carry-over: no deploy digest for this type, the entry keeps its type and stored reference",
				zap.String("image", uuidString(r.ID)), zap.String("name", r.Name), zap.String("type", r.ImageType.String), zap.String("reference", r.Reference))
			continue
		}
		done, err := a.carryOver(ctx, r.ID, r.ImageType.String, ref)
		if err != nil {
			a.log.Warn("type image carry-over failed, it is tried again at the next start",
				zap.String("image", uuidString(r.ID)), zap.String("type", r.ImageType.String), zap.Error(err))
			continue
		}
		if done {
			carried++
		}
	}
	return carried
}

// carryOver moves one entry in its own transaction. false: the entry no
// longer has that type (another instance carried it over first).
func (a *HarnessImageAPI) carryOver(ctx context.Context, id pgtype.UUID, typ, ref string) (bool, error) {
	done := false
	err := a.store.inTx(ctx, func(tx harnessImageTx) error {
		old, err := tx.GetHarnessImageForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		if !old.ImageType.Valid || old.ImageType.String != typ || old.Builtin {
			return nil
		}
		n, err := tx.CarryOverHarnessImageType(ctx, sqlc.CarryOverHarnessImageTypeParams{Reference: ref, ID: old.ID})
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		done = true
		if old.Reference == ref {
			return nil
		}
		row := old
		row.Reference = ref
		return a.auditCatalog(ctx, tx, "system", "patch", row,
			"reference "+old.Reference+" -> "+ref+" (carried over from the deploy-built type image, IMM-3109)")
	})
	return done, err
}

// usableTypeImages is the deploy's type map without the entries that cannot
// launch (a malformed or reserved type, no prefix to allow it, or a reference
// that fails the catalog rule), each logged.
func (a *HarnessImageAPI) usableTypeImages(m map[string]string) map[string]string {
	kept := map[string]string{}
	for typ, ref := range m {
		var err error
		switch {
		case !imageTypeRE.MatchString(typ):
			err = fmt.Errorf("not a lowercase name like coding or ops")
		case typ == ReservedImageType:
			err = fmt.Errorf("%q is the stock image's repository", typ)
		case a.prefix == "":
			err = errors.New("type images need HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX to be set")
		default:
			err = runtime.CheckCatalogImage(a.prefix, ref)
		}
		if err != nil {
			a.log.Warn("type image dropped: entries of this type keep their stored reference",
				zap.String("type", typ), zap.String("reference", ref), zap.Error(err))
			continue
		}
		kept[typ] = ref
	}
	return kept
}
