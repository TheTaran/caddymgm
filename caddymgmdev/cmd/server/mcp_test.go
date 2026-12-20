package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPTokenHashPersistsInSettings(t *testing.T) {
	settings := Settings{MCPTokens: []MCPToken{{ID: "test", TokenHash: "persisted-hash"}}}
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	var restored Settings
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if len(restored.MCPTokens) != 1 || restored.MCPTokens[0].TokenHash != "persisted-hash" {
		t.Fatalf("MCP token hash was not persisted: %#v", restored.MCPTokens)
	}
}

func TestUpdateMCPTokenChangesPermissionsWithoutRotatingSecret(t *testing.T) {
	app := &App{
		settingsPath: filepath.Join(t.TempDir(), "settings.json"),
		settings: Settings{MCPTokens: []MCPToken{{
			ID:        "token-1",
			Name:      "Read-only agent",
			TokenHash: "unchanged-secret-hash",
			Scopes:    []string{"hosts:read"},
			CreatedAt: "2026-11-27T10:00:00Z",
			LastUsed:  "2026-11-27T11:00:00Z",
			Requests:  7,
		}}},
	}
	req := httptest.NewRequest(http.MethodPut, "/api/mcp/tokens/token-1", strings.NewReader(`{"name":"Deployment agent","scopes":["hosts:read","hosts:write"]}`))
	res := httptest.NewRecorder()
	app.handleUpdateMCPToken(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", res.Code, http.StatusOK, res.Body.String())
	}
	token := app.settings.MCPTokens[0]
	if token.Name != "Deployment agent" || strings.Join(token.Scopes, ",") != "hosts:read,hosts:write" {
		t.Fatalf("updated token = %#v", token)
	}
	if token.TokenHash != "unchanged-secret-hash" || token.CreatedAt != "2026-11-27T10:00:00Z" || token.LastUsed != "2026-11-27T11:00:00Z" || token.Requests != 7 {
		t.Fatalf("token metadata was changed: %#v", token)
	}
	if strings.Contains(res.Body.String(), "unchanged-secret-hash") {
		t.Fatal("token hash was returned by update endpoint")
	}
}

func TestMCPRequiresBearerToken(t *testing.T) {
	hash := sha256.Sum256([]byte("test-token"))
	app := &App{settings: Settings{MCPTokens: []MCPToken{{ID: "test", TokenHash: fmt.Sprintf("%x", hash), Scopes: []string{"hosts:read", "reports:read"}}}}}
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	res := httptest.NewRecorder()
	app.handleMCP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusUnauthorized)
	}
}

func TestMCPInitializeAndToolsList(t *testing.T) {
	hash := sha256.Sum256([]byte("test-token"))
	app := &App{settings: Settings{MCPTokens: []MCPToken{{ID: "test", TokenHash: fmt.Sprintf("%x", hash), Scopes: []string{"hosts:read", "reports:read"}}}}}
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer test-token")
		res := httptest.NewRecorder()
		app.handleMCP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d: %s", res.Code, http.StatusOK, res.Body.String())
		}
	}
}

func TestMCPToolsListHonorsTokenScopes(t *testing.T) {
	readOnly := MCPToken{Scopes: []string{"hosts:read", "reports:read"}}
	tools := mcpToolsForToken(readOnly)
	seen := map[string]bool{}
	for _, tool := range tools {
		seen[tool.Name] = true
	}
	if !seen["list_web_hosts"] || !seen["get_component_versions"] || !seen["get_security_report"] || !seen["get_geo_access_report"] || !seen["get_mcp_usage_report"] {
		t.Fatalf("expected permitted tools, got %#v", seen)
	}
	for _, name := range []string{"create_web_host", "get_settings", "get_access_logs", "list_certificates"} {
		if seen[name] {
			t.Fatalf("unexpected tool %q for a read-only token", name)
		}
	}
}

func TestMCPReportToolsReturnDashboardData(t *testing.T) {
	app := &App{demoData: true}
	token := MCPToken{Scopes: []string{"reports:read"}}
	request := httptest.NewRequest(http.MethodPost, "/mcp", nil)

	for name, arguments := range map[string]map[string]any{
		"get_security_report":   {"period": "1h", "eventLimit": float64(3)},
		"get_geo_access_report": {"limit": float64(2)},
		"get_mcp_usage_report":  {},
	} {
		result, err := app.callMCPTool(request, token, name, arguments)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		content, ok := result.(map[string]any)["content"].([]map[string]string)
		if !ok || len(content) != 1 || !json.Valid([]byte(content[0]["text"])) {
			t.Fatalf("%s returned invalid MCP content: %#v", name, result)
		}
	}
}

func TestMCPWriteToolRequiresWriteScope(t *testing.T) {
	app := &App{}
	_, err := app.callMCPTool(httptest.NewRequest(http.MethodPost, "/mcp", nil), MCPToken{Scopes: []string{"hosts:read"}}, "delete_web_host", map[string]any{"id": "example"})
	if err == nil || !strings.Contains(err.Error(), "hosts:write") {
		t.Fatalf("error = %v, want missing hosts:write", err)
	}
}

func TestMCPAdditionalToolsRequireTheirScopes(t *testing.T) {
	app := &App{}
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	for name, scope := range map[string]string{
		"apply_pending_changes":        "config:apply",
		"replace_external_blocklists":  "protection:write",
		"refresh_external_blocklists":  "protection:write",
		"get_caddy_service_logs":       "logs:service",
		"get_oidc_events":              "logs:oidc",
		"renew_certificate":            "certificates:renew",
		"upload_root_ca":               "certificates:upload",
		"get_auth_providers":           "auth:read",
		"update_auth_providers":        "auth:write",
		"list_mcp_tokens":              "tokens:read",
		"create_mcp_token":             "tokens:write",
		"update_mcp_token":             "tokens:write",
		"revoke_mcp_token":             "tokens:write",
		"get_admin_authentication":     "admin:read",
		"update_admin_authentication":  "admin:write",
		"update_web_interface":         "interface:write",
		"update_interface_preferences": "interface:write",
	} {
		_, err := app.callMCPTool(req, MCPToken{Scopes: []string{"reports:read"}}, name, map[string]any{})
		if err == nil || !strings.Contains(err.Error(), scope) {
			t.Errorf("%s: got %v; want missing %s", name, err, scope)
		}
	}
}

func TestMCPAdditionalScopesAreNotImplicit(t *testing.T) {
	token := MCPToken{Scopes: []string{"certificates:write", "logs:read", "settings:write"}}
	for _, tool := range mcpToolsForToken(token) {
		switch tool.Name {
		case "renew_certificate", "upload_root_ca", "get_caddy_service_logs", "get_oidc_events", "apply_pending_changes", "update_admin_authentication", "create_mcp_token":
			t.Errorf("new privileged tool %q was granted implicitly", tool.Name)
		}
	}
}

func TestMCPRenewCertificateRejectsURLMetacharacters(t *testing.T) {
	app := &App{}
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	for _, id := range []string{"example.test?other", "example.test#other", "example.test%2fother", "example.test/other"} {
		_, err := app.callMCPTool(req, MCPToken{Scopes: []string{"certificates:renew"}}, "renew_certificate", map[string]any{"id": id})
		if err == nil || !strings.Contains(err.Error(), "invalid web host ID") {
			t.Errorf("id %q: got %v", id, err)
		}
	}
}

func TestMCPRejectsAmbiguousReplacementInputs(t *testing.T) {
	app := &App{}
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	for _, tc := range []struct {
		tool, scope string
		args        map[string]any
	}{
		{"replace_external_blocklists", "protection:write", map[string]any{"externalBlocklists": nil}},
		{"update_auth_providers", "auth:write", map[string]any{"oidc": nil}},
		{"update_auth_providers", "auth:write", map[string]any{"oidc": map[string]any{}}},
		{"update_admin_authentication", "admin:write", map[string]any{"oidc": map[string]any{}}},
	} {
		if _, err := app.callMCPTool(req, MCPToken{Scopes: []string{tc.scope}}, tc.tool, tc.args); err == nil {
			t.Errorf("%s accepted ambiguous input", tc.tool)
		}
	}
}

func TestMCPApplyStagesUntilExplicitApply(t *testing.T) {
	loads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { loads++; w.WriteHeader(http.StatusOK) }))
	defer server.Close()
	configPath := filepath.Join(t.TempDir(), "Caddyfile")
	if err := os.WriteFile(configPath, []byte("# active\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	app := &App{configPath: configPath, caddyMode: "api", caddyAPIURL: server.URL, httpClient: server.Client(), webPort: "8080"}
	site := Site{ID: "pending.example.test", Address: "pending.example.test", Mode: "proxy", Upstream: "http://app:3000", TLSMode: "off", Enabled: true}
	if err := app.stageCaddyConfigLocked("", []Site{site}, ""); err != nil {
		t.Fatal(err)
	}
	if loads != 0 {
		t.Fatal("staging reloaded Caddy")
	}
	_, err := app.callMCPTool(httptest.NewRequest(http.MethodPost, "/mcp", nil), MCPToken{Scopes: []string{"config:apply"}}, "apply_pending_changes", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if loads != 1 || app.hasPendingConfigLocked() {
		t.Fatalf("loads=%d pending=%t", loads, app.hasPendingConfigLocked())
	}
}

func TestMCPAdminAuthenticationDoesNotExposeSecretsAndRespectsEnvironment(t *testing.T) {
	t.Setenv("CADDYMGM_ADMIN_USER", "managed")
	app := &App{settingsPath: filepath.Join(t.TempDir(), "settings.json"), settings: Settings{Username: "stored", PasswordHash: "secret-hash", OIDC: OIDCSettings{ClientSecret: "secret-value"}}}
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	result, err := app.callMCPTool(req, MCPToken{Scopes: []string{"admin:read"}}, "get_admin_authentication", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(result)
	if strings.Contains(string(encoded), "secret-value") || strings.Contains(string(encoded), "secret-hash") {
		t.Fatal("authentication response disclosed secrets")
	}
	_, err = app.callMCPTool(req, MCPToken{Scopes: []string{"admin:write"}}, "update_admin_authentication", map[string]any{"username": "new-admin"})
	if err == nil || !strings.Contains(err.Error(), "managed by environment") {
		t.Fatalf("error = %v", err)
	}
	if app.settings.Username != "stored" {
		t.Fatal("environment-managed username was changed")
	}
}

func TestMCPTokenManagementCannotEscalateOrChangeOwnToken(t *testing.T) {
	app := &App{settingsPath: filepath.Join(t.TempDir(), "settings.json")}
	caller := MCPToken{ID: "caller", Scopes: []string{"tokens:write", "hosts:read"}}
	app.settings.MCPTokens = []MCPToken{caller, {ID: "privileged", Scopes: []string{"hosts:write"}}}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"create_mcp_token", map[string]any{"name": "escalation", "scopes": []string{"hosts:write"}}},
		{"update_mcp_token", map[string]any{"id": "caller", "name": "self", "scopes": []string{"hosts:read"}}},
		{"revoke_mcp_token", map[string]any{"id": "privileged"}},
	} {
		if _, err := app.mcpManageToken(caller, tc.name, tc.args); err == nil {
			t.Errorf("%s accepted forbidden operation", tc.name)
		}
	}
	if len(app.settings.MCPTokens) != 2 {
		t.Fatal("forbidden action changed tokens")
	}
	if _, err := app.mcpManageToken(caller, "create_mcp_token", map[string]any{"name": "reader", "scopes": []string{"hosts:read"}}); err != nil {
		t.Fatal(err)
	}
	if len(app.settings.MCPTokens) != 3 || app.settings.MCPTokens[2].TokenHash == "" {
		t.Fatal("delegated token not saved")
	}
}
