package control

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestSubresourceRoutesRequireAuthentication(t *testing.T) {
	r := chi.NewRouter()
	doc := Mount(r, mountDeps(t)).OpenAPI()
	for path, id := range map[string]string{
		"/models/{ref}/hosts":    "model_hosts",
		"/models/{ref}/pricing":  "model_pricing",
		"/models/{ref}/policies": "model_policies",
		"/hosts/{ref}/models":    "host_models",
		"/hosts/{ref}/keys":      "host_keys",
		"/hosts/{ref}/policies":  "host_policies",
		"/pools/{ref}/keys":      "pool_keys",
		"/accounts/{ref}/keys":   "account_keys",
	} {
		item := doc.Paths[path]
		if item == nil || item.Get == nil || item.Get.OperationID != id {
			t.Errorf("missing GET %s with operation ID %s", path, id)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, strings.Replace(path, "{ref}", "example", 1), nil))
		if w.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s returned %d, want 401", id, w.Code)
		}
	}
}
