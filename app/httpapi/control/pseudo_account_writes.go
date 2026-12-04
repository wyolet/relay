// The account writes the pseudo kinds share: the checks POST and PUT /accounts run, and an account's policy set through the code PUT /accounts/{ref}/policy runs.

package control

import (
	"context"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/pseudo"
)

// accountChecks are the checks the accounts routes run.
func accountChecks(d Deps) kindChecks[account.Account] {
	return kindChecks[account.Account]{
		plural: "accounts", singular: "account", authz: sharerAuthz{Authorizer: d.Authz, d: d}, gov: d.Catalog,
		validate: func(a *account.Account) error { return a.Validate() },
		guard:    guardAccount(d),
	}
}

// setPolicyStep sets v's account's policy through the code PUT /accounts/{ref}/policy runs, with its checks, and keeps its audit row; v.Set becomes the account as written.
func (w *pseudoWrite) setPolicyStep(ctx context.Context, d Deps, v *pseudo.AccountPolicy) error {
	written, row, err := d.applyAccountPolicy(ctx, v.Account.Meta.ID, v.PolicyID)
	if err != nil {
		return err
	}
	v.Set = *written
	if row != nil {
		w.audit = append(w.audit, *row)
	}
	return nil
}
