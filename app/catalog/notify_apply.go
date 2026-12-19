package catalog

import (
	"context"
	"fmt"
	"strings"
)

// Another transaction may delete a row between NOTIFY and the read.
// Treat that as a delete, but leave the snapshot alone on a read error.
func applyRow[T any](ctx context.Context, e drainedEvent, store rowGetter[T], upsert func(*T) error, remove func(string) error) error {
	if e.Op == "delete" {
		return remove(e.ID)
	}
	row, err := store.Get(ctx, e.ID)
	if err != nil {
		return err
	}
	if row == nil {
		return remove(e.ID)
	}
	return upsert(row)
}

func (l *Listener) applyEvent(ctx context.Context, e drainedEvent) error {
	switch e.Kind {
	case "provider":
		return applyRow(ctx, e, l.stores.provider, l.cat.ApplyProviderUpsert, l.cat.ApplyProviderDelete)
	case "host":
		return applyRow(ctx, e, l.stores.host, l.cat.ApplyHostUpsert, l.cat.ApplyHostDelete)
	case "model":
		return applyRow(ctx, e, l.stores.model, l.cat.ApplyModelUpsert, l.cat.ApplyModelDelete)
	case "hostkey":
		return applyRow(ctx, e, l.stores.hostkey, l.cat.ApplyHostKeyUpsert, l.cat.ApplyHostKeyDelete)
	case "ratelimit":
		return applyRow(ctx, e, l.stores.ratelimit, l.cat.ApplyRateLimitUpsert, l.cat.ApplyRateLimitDelete)
	case "policy":
		return applyRow(ctx, e, l.stores.policy, l.cat.ApplyPolicyUpsert, l.cat.ApplyPolicyDelete)
	case "pricing":
		return applyRow(ctx, e, l.stores.pricing, l.cat.ApplyPricingUpsert, l.cat.ApplyPricingDelete)
	case "relaykey":
		return applyRow(ctx, e, l.stores.key, l.cat.ApplyKeyUpsert, l.cat.ApplyKeyDelete)
	case "team":
		return applyRow(ctx, e, l.stores.team, l.cat.ApplyTeamUpsert, l.cat.ApplyTeamDelete)
	case "project":
		return applyRow(ctx, e, l.stores.project, l.cat.ApplyProjectUpsert, l.cat.ApplyProjectDelete)
	case "serviceaccount":
		return applyRow(ctx, e, l.stores.serviceAccount, l.cat.ApplyServiceAccountUpsert, l.cat.ApplyServiceAccountDelete)
	case "group":
		return applyRow(ctx, e, l.stores.group, l.cat.ApplyGroupUpsert, l.cat.ApplyGroupDelete)
	case "role":
		return applyRow(ctx, e, l.stores.role, l.cat.ApplyRoleUpsert, l.cat.ApplyRoleDelete)
	case "rolebinding":
		return applyRow(ctx, e, l.stores.roleBinding, l.cat.ApplyRoleBindingUpsert, l.cat.ApplyRoleBindingDelete)
	case "hostbinding":
		// Binding changes can affect several model indexes at once.
		return l.cat.Reload(ctx)

	case "overlay":
		// Composite-key payload: id slot carries "kind|resource_id"
		// (see migration 000022's overlay_notify()).
		kind, resourceID, ok := strings.Cut(e.ID, "|")
		if !ok || l.stores.overlay == nil {
			return nil
		}
		if e.Op == "delete" {
			return l.cat.ApplyOverlayDelete(kind, resourceID)
		}
		o, err := l.stores.overlay.Get(ctx, kind, resourceID)
		if err != nil {
			return err
		}
		if o == nil {
			return l.cat.ApplyOverlayDelete(kind, resourceID)
		}
		return l.cat.ApplyOverlayUpsert(o)

	case "user":
		// Users are not catalog rows; only their token version and disabled flag reach the snapshot, and both are cheap enough to rebuild whole.
		return l.cat.ReloadTokenVersions(ctx)

	case "settings":
		if e.Op == "delete" {
			l.cat.settings.applyDelete(e.ID)
			return nil
		}
		return l.cat.settings.applyUpsert(ctx, e.ID)

	case "secretkey":
		if l.stores.secretKeys == nil {
			return nil
		}
		return l.stores.secretKeys.KeyChanged(ctx, e.ID)

	case "account", "pool", "budget":
		// Stored and announced, but the snapshot does not hold these kinds yet.
		return nil
	}
	// parseEvent already refused anything not in validKinds, so reaching
	// here means a kind was added there without a case below — which would
	// otherwise be a silently ignored NOTIFY.
	return fmt.Errorf("catalog notify: no handler for kind %q", e.Kind)
}
