package gateway

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Gateway has no anonymous mode: no-auth settings must never open it.
func TestGatewayNoAuthSettingsNeverGrantAnonymousAccess(t *testing.T) {
	load := func(mode, listen string) (*Config, error) {
		path := filepath.Join(t.TempDir(), "gateway.json")
		data := `{"version":1,"public_base_url":"http://127.0.0.1:19090","listen_addr":"` + listen + `","auth":{"mode":"` + mode + `","token_env":"CODENCER_TEST_GATEWAY_TOKEN"},"dev_noauth":{"enabled":true,"scopes":["runs:write"]}}`
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadConfig(path)
	}
	for _, listen := range []string{"127.0.0.1:19090", "0.0.0.0:19090"} {
		if _, err := load("dev-noauth", listen); err == nil {
			t.Fatalf("auth.mode dev-noauth on %s must be rejected", listen)
		}
		cfg, err := load("bearer-dev", listen)
		if err != nil {
			if strings.Contains(err.Error(), "dev_noauth") {
				continue // rejecting the unknown setting is equally safe
			}
			t.Fatal(err)
		}
		server, err := NewServer(cfg, ServerOptions{})
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/gateway/v1/whoami", nil))
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous whoami on %s = %d, want 401", listen, recorder.Code)
		}
	}
}
