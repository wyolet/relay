package pseudo

import (
	"github.com/wyolet/relay/app/account"
)

// AccountPolicy sets an existing account's policy with the write PUT /accounts/{ref}/policy makes, an update of the account; with no PolicyID it clears the policy. Set is the account as that write left it, what the plan check sees.
type AccountPolicy struct {
	Account  *account.Account
	PolicyID string
	Set      account.Account
}

// setPolicy is the step setting acc's policy to policyID, at pointer.
func setPolicy(acc *account.Account, policyID, pointer string) Row {
	ap := &AccountPolicy{Account: acc, PolicyID: policyID, Set: *acc}
	ap.Set.Spec.PolicyID = policyID
	return Row{Kind: "account", Pointer: pointer, Meta: &ap.Set.Meta, Value: ap, Op: OpUpdate}
}
