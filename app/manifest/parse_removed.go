package manifest

// removedFields are spec fields v1alpha3 dropped from relay's own kinds, with
// what replaces each; the catalog parser refuses a document carrying one.
// Policy's are registered with the catalog kinds.
var removedFields = map[string]map[string]string{
	"HostKey":        {"policyId": "account, plus the account's spec.policy naming its tier policy"},
	"Team":           {"budget": "a Budget linked by the policy the team's account names"},
	"Project":        {"budget": "a Budget linked by the policy the project's account names"},
	"Key":            {"policy": "spec.policy on the account the key runs in"},
	"ServiceAccount": {"policy": "spec.policy on the service account's account"},
}
