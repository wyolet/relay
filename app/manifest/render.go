package manifest

import (
	"bytes"
	"fmt"
	"path"
	"strings"

	"gopkg.in/yaml.v3"

	authmanifest "github.com/wyolet/relay/auth/manifest"
)

// SchemaVersion is the path segment the JSON Schemas are served under —
// the trailing element of APIVersion, so the two can never drift.
var SchemaVersion = path.Base(APIVersion)

// Render writes docs as a multi-document YAML bundle. Each document is
// preceded by the editor `$schema` directive pointing at the relay's own
// schema endpoint; schemaBase is the deployment's public origin, or empty
// for a relative (same-origin) reference.
//
// This is the package's only YAML writer — everything else parses.
func Render(docs []Document, schemaBase string) ([]byte, error) {
	var buf bytes.Buffer
	first := true
	for _, d := range docs {
		kind, body := d.unpack()
		if body == nil && d.User == nil {
			continue
		}
		if !first {
			buf.WriteString("---\n")
		}
		first = false
		// An account has no relay DTO or relay schema; the auth module renders it.
		if d.User != nil {
			out, err := authmanifest.Render([]*authmanifest.Document{d.User})
			if err != nil {
				return nil, err
			}
			buf.Write(out)
			continue
		}
		buf.WriteString(SchemaRef(kind, schemaBase))
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(body); err != nil {
			return nil, fmt.Errorf("manifest: render %s: %w", kind, err)
		}
		if err := enc.Close(); err != nil {
			return nil, fmt.Errorf("manifest: render %s: %w", kind, err)
		}
	}
	return buf.Bytes(), nil
}

// SchemaRef is the yaml-language-server directive line for one kind.
func SchemaRef(kind, base string) string {
	return fmt.Sprintf("# yaml-language-server: $schema=%s/api/schemas/%s/%s.schema.json\n",
		strings.TrimSuffix(base, "/"), SchemaVersion, kind)
}

// Meta returns a pointer to the document's metadata block, or nil for an
// empty document. Render-side callers use it to rewrite owner references
// from ids to names.
func (d Document) Meta() *WireMeta {
	return PayloadMeta(d.Payload())
}

// PayloadMeta provides the same metadata to the renderer and the apply
// planner, which already has the concrete DTO. It returns nil for other values.
func PayloadMeta(payload any) *WireMeta {
	switch v := payload.(type) {
	case *ProviderDTO:
		return &v.Metadata
	case *HostDTO:
		return &v.Metadata
	case *ModelDTO:
		return &v.Metadata
	case *HostKeyDTO:
		return &v.Metadata
	case *PolicyDTO:
		return &v.Metadata
	case *AccountDTO:
		return &v.Metadata
	case *PoolDTO:
		return &v.Metadata
	case *BudgetDTO:
		return &v.Metadata
	case *RateLimitDTO:
		return &v.Metadata
	case *KeyDTO:
		return &v.Metadata
	case *PricingDTO:
		return &v.Metadata
	case *HostBindingDTO:
		return &v.Metadata
	case *TeamDTO:
		return &v.Metadata
	case *ProjectDTO:
		return &v.Metadata
	case *ServiceAccountDTO:
		return &v.Metadata
	case *GroupDTO:
		return &v.Metadata
	case *RoleDTO:
		return &v.Metadata
	case *RoleBindingDTO:
		return &v.Metadata
	case *OverlayDTO:
		return &v.Metadata
	}
	return nil
}

// Payload returns the concrete DTO carried by the document, or nil when the
// document is empty or of a kind that is never rendered (Setting's spec is a
// raw node the settings store owns).
func (d Document) Payload() any {
	_, payload := d.unpack()
	return payload
}
