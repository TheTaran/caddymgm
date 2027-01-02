package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const mcpJSONBodyLimit = 256 << 10

var mcpAllowedScopes = []string{"hosts:read", "hosts:write", "protection:read", "protection:write", "certificates:read", "certificates:write", "certificates:renew", "certificates:upload", "logs:read", "logs:service", "logs:oidc", "settings:read", "settings:write", "interface:write", "reports:read", "config:apply", "auth:read", "auth:write", "tokens:read", "tokens:write", "admin:read", "admin:write"}

type mcpRequest struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      any            `json:"id,omitempty"`
	Method  string         `json:"method"`
	Params  map[string]any `json:"params,omitempty"`
}

func (a *App) handleMCP(w http.ResponseWriter, r *http.Request) {
	token, ok := a.authorizeMCP(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="CaddyMGM MCP"`)
		writeError(w, http.StatusUnauthorized, errors.New("MCP bearer token required"))
		return
	}
	var request mcpRequest
	if err := decodeJSONBody(w, r, &request, mcpJSONBodyLimit); err != nil || request.JSONRPC != "2.0" || request.Method == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "error": map[string]any{"code": -32600, "message": "invalid JSON-RPC request"}, "id": nil})
		return
	}
	if request.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	result, err := a.mcpResult(r, request, token)
	a.recordMCPRequest(token.ID, request.Method, request.Params, err == nil, result)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": request.ID, "error": map[string]any{"code": -32602, "message": err.Error()}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
}

func (a *App) authorizeMCP(r *http.Request) (MCPToken, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	value := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(value, "Bearer ") {
		return MCPToken{}, false
	}
	value = strings.TrimSpace(strings.TrimPrefix(value, "Bearer "))
	hash := sha256.Sum256([]byte(value))
	for index := range a.settings.MCPTokens {
		token := &a.settings.MCPTokens[index]
		if len(token.TokenHash) == len(fmt.Sprintf("%x", hash)) && subtle.ConstantTimeCompare([]byte(token.TokenHash), []byte(fmt.Sprintf("%x", hash))) == 1 {
			token.LastUsed = time.Now().UTC().Format(time.RFC3339)
			token.Requests++
			_ = a.saveSettingsLocked()
			return *token, true
		}
	}
	return MCPToken{}, false
}

func (a *App) handleCreateMCPToken(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	if err := decodeJSONBody(w, r, &payload, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid MCP token request"))
		return
	}
	name := strings.TrimSpace(payload.Name)
	if name == "" {
		name = "MCP token"
	}
	if len(name) > 80 {
		writeError(w, http.StatusBadRequest, errors.New("MCP token name is too long"))
		return
	}
	scopes, err := normalizeMCPScopes(payload.Scopes)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	token := secureRandomHex(32)
	hash := sha256.Sum256([]byte(token))
	a.settings.MCPTokens = append(a.settings.MCPTokens, MCPToken{ID: newID(), Name: name, TokenHash: fmt.Sprintf("%x", hash), Scopes: scopes, CreatedAt: time.Now().UTC().Format(time.RFC3339)})
	if err := a.saveSettingsLocked(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"token": token, "endpoint": "/mcp"})
}

func (a *App) handleDeleteMCPToken(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	id := strings.TrimPrefix(r.URL.Path, "/api/mcp/tokens/")
	if id == "" || r.URL.Path == "/api/mcp/token" {
		a.settings.MCPTokens = nil
	} else {
		remaining := a.settings.MCPTokens[:0]
		for _, token := range a.settings.MCPTokens {
			if token.ID != id {
				remaining = append(remaining, token)
			}
		}
		a.settings.MCPTokens = remaining
	}
	if err := a.saveSettingsLocked(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleUpdateMCPToken changes only the metadata and permissions of an
// existing token. Its ID and secret hash intentionally remain untouched, so
// connected agents can continue using the same bearer token immediately.
func (a *App) handleUpdateMCPToken(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/mcp/tokens/"))
	if id == "" || strings.Contains(id, "/") {
		writeError(w, http.StatusBadRequest, errors.New("MCP token ID is required"))
		return
	}
	var payload struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	if err := decodeJSONBody(w, r, &payload, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid MCP token request"))
		return
	}
	name := strings.TrimSpace(payload.Name)
	if name == "" || len(name) > 80 {
		writeError(w, http.StatusBadRequest, errors.New("MCP token name must be between 1 and 80 characters"))
		return
	}
	scopes, err := normalizeMCPScopes(payload.Scopes)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	for index := range a.settings.MCPTokens {
		token := &a.settings.MCPTokens[index]
		if token.ID != id {
			continue
		}
		token.Name = name
		token.Scopes = scopes
		if err := a.saveSettingsLocked(); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		updated := *token
		updated.TokenHash = ""
		writeJSON(w, http.StatusOK, updated)
		return
	}
	writeError(w, http.StatusNotFound, errors.New("MCP token not found"))
}

func (a *App) handleMCPReport(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	requests, successful, bytes := len(a.settings.MCPRequests), 0, 0
	byTool := map[string]int{}
	for _, request := range a.settings.MCPRequests {
		if request.Success {
			successful++
		}
		bytes += request.Bytes
		byTool[request.Tool]++
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": requests, "successful": successful, "failed": requests - successful, "responseBytes": bytes, "byTool": byTool, "recent": a.settings.MCPRequests})
}

func normalizeMCPScopes(scopes []string) ([]string, error) {
	allowed := map[string]bool{}
	for _, scope := range mcpAllowedScopes {
		allowed[scope] = true
	}
	result := make([]string, 0, len(scopes))
	seen := map[string]bool{}
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if !allowed[scope] {
			return nil, errors.New("invalid MCP scope")
		}
		if !seen[scope] {
			seen[scope] = true
			result = append(result, scope)
		}
	}
	if len(result) == 0 {
		return nil, errors.New("select at least one MCP scope")
	}
	return result, nil
}

func (a *App) mcpResult(r *http.Request, request mcpRequest, token MCPToken) (any, error) {
	switch request.Method {
	case "initialize":
		return map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "caddymgm", "version": version}}, nil
	case "tools/list":
		return map[string]any{"tools": mcpToolsForToken(token)}, nil
	case "tools/call":
		name, _ := request.Params["name"].(string)
		arguments, err := mcpArguments(request.Params)
		if err != nil {
			return nil, err
		}
		return a.callMCPTool(r, token, name, arguments)
	default:
		return nil, errors.New("unsupported MCP method")
	}
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Scope       string         `json:"-"`
}

func mcpToolsForToken(token MCPToken) []mcpTool {
	object := func(properties map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": properties}
	}
	stringField := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	tools := []mcpTool{
		{"list_web_hosts", "List managed Caddy web hosts and their enabled state.", object(map[string]any{}), "hosts:read"},
		{"get_web_host", "Read one managed web host by its ID.", object(map[string]any{"id": stringField("Web host ID.")}), "hosts:read"},
		{"create_web_host", "Create a web host. The change is staged and must be applied separately in CaddyMGM.", object(map[string]any{"site": map[string]any{"type": "object"}}), "hosts:write"},
		{"update_web_host", "Replace a web host configuration. The change is staged and must be applied separately in CaddyMGM.", object(map[string]any{"id": stringField("Web host ID."), "site": map[string]any{"type": "object"}}), "hosts:write"},
		{"set_web_host_enabled", "Enable or disable a web host. The change is staged and must be applied separately in CaddyMGM.", object(map[string]any{"id": stringField("Web host ID."), "enabled": map[string]any{"type": "boolean"}}), "hosts:write"},
		{"delete_web_host", "Delete a web host. The change is staged and must be applied separately in CaddyMGM.", object(map[string]any{"id": stringField("Web host ID.")}), "hosts:write"},
		{"get_web_protection", "Read the global web protection policy and manual IP lists.", object(map[string]any{}), "protection:read"},
		{"get_external_blocklist_stats", "Read matching blocked-request counts per external list from retained logs.", object(map[string]any{}), "protection:read"},
		{"update_global_web_protection", "Update the global country protection policy. IP lists remain unchanged. The change is staged.", object(map[string]any{"webProtection": map[string]any{"type": "object"}}), "protection:write"},
		{"update_manual_ip_lists", "Replace global manual allow/block IP and DNS lists. The change is staged.", object(map[string]any{"manualIpLists": map[string]any{"type": "array"}}), "protection:write"},
		{"replace_external_blocklists", "Replace external blocklists, fetching new feeds. The change is staged.", object(map[string]any{"externalBlocklists": map[string]any{"type": "array"}}), "protection:write"},
		{"refresh_external_blocklists", "Refresh all configured external blocklists and stage the change.", object(map[string]any{}), "protection:write"},
		{"list_certificates", "List configured ACME authorities and managed certificate expiry information.", object(map[string]any{}), "certificates:read"},
		{"replace_acme_authorities", "Replace configured ACME authorities. The change is staged and must be applied separately in CaddyMGM.", object(map[string]any{"authorities": map[string]any{"type": "array"}}), "certificates:write"},
		{"renew_certificate", "Force certificate renewal for an enabled ACME host; this removes existing local certificate files and reloads Caddy.", object(map[string]any{"id": stringField("Web host ID.")}), "certificates:renew"},
		{"upload_root_ca", "Upload a PEM-encoded root CA certificate without replacing existing files.", object(map[string]any{"filename": stringField("Certificate filename."), "certificate": stringField("PEM-encoded certificate.")}), "certificates:upload"},
		{"get_access_logs", "Read recent access logs for a web host. Sensitive request headers are not included.", object(map[string]any{"siteId": stringField("Web host ID."), "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200}}), "logs:read"},
		{"get_caddy_service_logs", "Read recent Caddy service logs.", object(map[string]any{"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200}}), "logs:service"},
		{"get_oidc_events", "Read recent OIDC authentication events, including user information.", object(map[string]any{"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200}}), "logs:oidc"},
		{"get_settings", "Read non-secret CaddyMGM settings.", object(map[string]any{}), "settings:read"},
		{"update_log_settings", "Update log retention. This does not reload Caddy.", object(map[string]any{"logRetention": map[string]any{"type": "integer", "minimum": 25}}), "settings:write"},
		{"update_client_ip_settings", "Update visitor IP source and forwarding settings. The change is staged.", object(map[string]any{"clientIp": map[string]any{"type": "object"}}), "settings:write"},
		{"update_web_interface", "Replace the management web interface host, upstream, TLS and ACME settings. The change is staged.", object(map[string]any{"webInterface": map[string]any{"type": "object"}}), "interface:write"},
		{"update_interface_preferences", "Update interface name or hide local dashboard IPs. The change takes effect immediately.", object(map[string]any{"appName": stringField("Optional interface name."), "hideLocalDashboardIps": map[string]any{"type": "boolean"}}), "interface:write"},
		{"get_auth_providers", "Read the website OIDC provider configuration without its client secret.", object(map[string]any{}), "auth:read"},
		{"update_auth_providers", "Replace the website OIDC provider configuration and stage the change. An empty client secret preserves the existing secret.", object(map[string]any{"oidc": map[string]any{"type": "object"}}), "auth:write"},
		{"get_admin_authentication", "Read CaddyMGM administrator authentication settings without secrets.", object(map[string]any{}), "admin:read"},
		{"update_admin_authentication", "Update administrator username, password or OIDC settings. Environment-managed credentials cannot be changed.", object(map[string]any{"username": stringField("Optional administrator username."), "password": stringField("Optional new administrator password."), "oidc": map[string]any{"type": "object"}}), "admin:write"},
		{"list_mcp_tokens", "List MCP token metadata without token secrets or hashes.", object(map[string]any{}), "tokens:read"},
		{"create_mcp_token", "Create a token with a subset of your own permissions. The secret is returned once.", object(map[string]any{"name": stringField("Token name."), "scopes": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}), "tokens:write"},
		{"update_mcp_token", "Replace another token's name and permissions without rotating its secret; permissions are limited to your own.", object(map[string]any{"id": stringField("Token ID."), "name": stringField("Token name."), "scopes": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}), "tokens:write"},
		{"revoke_mcp_token", "Revoke another token whose permissions are a subset of your own.", object(map[string]any{"id": stringField("Token ID.")}), "tokens:write"},
		{"get_component_versions", "Read current CaddyMGM component versions.", object(map[string]any{}), "reports:read"},
		{"get_pending_changes", "Read all changes that still need applying to Caddy.", object(map[string]any{}), "reports:read"},
		{"apply_pending_changes", "Apply all pending Caddy changes. This can affect all managed hosts and remove artifacts of deleted hosts.", object(map[string]any{}), "config:apply"},
		{"get_security_report", "Create a security report from retained access logs, including request and protection-block trends.", object(map[string]any{"period": map[string]any{"type": "string", "enum": []string{"1h", "6h", "1d", "7d", "30d"}, "description": "Report period; defaults to 1d."}, "siteId": stringField("Optional web host ID."), "eventLimit": map[string]any{"type": "integer", "minimum": 0, "maximum": 100, "description": "Maximum managed protection events; defaults to 20."}}), "reports:read"},
		{"get_geo_access_report", "Create a geographic access report with the most active source IPs and locations from retained logs.", object(map[string]any{"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "Maximum locations and source IPs; defaults to 25."}}), "reports:read"},
		{"get_mcp_usage_report", "Read MCP request totals, success/failure counts, response bytes, and recent tool usage.", object(map[string]any{}), "reports:read"},
	}
	result := make([]mcpTool, 0, len(tools))
	required := map[string][]string{
		"get_web_host": {"id"}, "create_web_host": {"site"}, "update_web_host": {"id", "site"},
		"set_web_host_enabled": {"id", "enabled"}, "delete_web_host": {"id"},
		"update_global_web_protection": {"webProtection"}, "update_manual_ip_lists": {"manualIpLists"},
		"replace_external_blocklists": {"externalBlocklists"}, "replace_acme_authorities": {"authorities"},
		"renew_certificate": {"id"}, "upload_root_ca": {"filename", "certificate"}, "get_access_logs": {"siteId"},
		"update_log_settings": {"logRetention"}, "update_client_ip_settings": {"clientIp"}, "update_web_interface": {"webInterface"}, "update_auth_providers": {"oidc"},
		"create_mcp_token": {"name", "scopes"}, "update_mcp_token": {"id", "name", "scopes"}, "revoke_mcp_token": {"id"},
	}
	for _, tool := range tools {
		if mcpScopeAllowed(token, tool.Scope) {
			if fields := required[tool.Name]; len(fields) > 0 {
				tool.InputSchema["required"] = fields
			}
			if tool.Name == "replace_external_blocklists" {
				properties := tool.InputSchema["properties"].(map[string]any)
				properties["externalBlocklists"] = map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"name": stringField("Unique feed name."), "url": stringField("HTTPS feed URL.")}, "required": []string{"name", "url"}}}
			}
			result = append(result, tool)
		}
	}
	return result
}

func mcpArguments(params map[string]any) (map[string]any, error) {
	if params == nil {
		return map[string]any{}, nil
	}
	if value, ok := params["arguments"]; ok {
		arguments, ok := value.(map[string]any)
		if !ok {
			return nil, errors.New("tool arguments must be an object")
		}
		return arguments, nil
	}
	return map[string]any{}, nil
}

func mcpRequire(token MCPToken, scope string) error {
	if !mcpScopeAllowed(token, scope) {
		return fmt.Errorf("MCP token lacks %s", scope)
	}
	return nil
}

func mcpDecodeArguments(arguments map[string]any, target any) error {
	content, err := json.Marshal(arguments)
	if err != nil {
		return errors.New("invalid tool arguments")
	}
	if err := json.Unmarshal(content, target); err != nil {
		return errors.New("invalid tool arguments")
	}
	return nil
}

func (a *App) callMCPTool(r *http.Request, token MCPToken, name string, arguments map[string]any) (any, error) {
	switch name {
	case "list_web_hosts":
		if err := mcpRequire(token, "hosts:read"); err != nil {
			return nil, err
		}
		sites, err := a.readSites()
		if err != nil {
			return nil, err
		}
		a.populateCertificateMetadata(sites)
		return mcpTextResult(sites), nil
	case "get_web_host":
		if err := mcpRequire(token, "hosts:read"); err != nil {
			return nil, err
		}
		id, err := mcpRequiredID(arguments)
		if err != nil {
			return nil, err
		}
		site, err := a.mcpSiteByID(id)
		if err != nil {
			return nil, err
		}
		a.populateSiteCertificateMetadata(&site)
		return mcpTextResult(site), nil
	case "create_web_host":
		if err := mcpRequire(token, "hosts:write"); err != nil {
			return nil, err
		}
		return a.mcpCreateSite(arguments)
	case "update_web_host":
		if err := mcpRequire(token, "hosts:write"); err != nil {
			return nil, err
		}
		return a.mcpUpdateSite(arguments)
	case "set_web_host_enabled":
		if err := mcpRequire(token, "hosts:write"); err != nil {
			return nil, err
		}
		return a.mcpSetSiteEnabled(arguments)
	case "delete_web_host":
		if err := mcpRequire(token, "hosts:write"); err != nil {
			return nil, err
		}
		return a.mcpDeleteSite(arguments)
	case "get_web_protection":
		if err := mcpRequire(token, "protection:read"); err != nil {
			return nil, err
		}
		a.mu.Lock()
		settings := a.publicSettingsLocked()
		a.mu.Unlock()
		return mcpTextResult(map[string]any{"webProtection": settings.WebProtection, "manualIpLists": settings.ManualIPLists, "externalBlocklists": settings.ExternalBlocklists, "externalBlockedIpCount": settings.ExternalBlockedIPCount}), nil
	case "get_external_blocklist_stats":
		if err := mcpRequire(token, "protection:read"); err != nil {
			return nil, err
		}
		return mcpInvokeHandler(r, http.MethodGet, "/api/external-blocklist-stats", nil, a.handleExternalBlocklistStats)
	case "update_global_web_protection":
		if err := mcpRequire(token, "protection:write"); err != nil {
			return nil, err
		}
		var payload struct {
			WebProtection WebProtection `json:"webProtection"`
		}
		if err := mcpDecodeArguments(arguments, &payload); err != nil {
			return nil, err
		}
		if err := normalizeWebProtection(&payload.WebProtection); err != nil {
			return nil, err
		}
		return a.mcpUpdateSettings(func(next *Settings) error {
			payload.WebProtection.BlockedIPs = manualIPListEntries(next.ManualIPLists, "block")
			payload.WebProtection.AllowedIPs = manualIPListEntries(next.ManualIPLists, "allow")
			next.WebProtection = payload.WebProtection
			return nil
		})
	case "update_manual_ip_lists":
		if err := mcpRequire(token, "protection:write"); err != nil {
			return nil, err
		}
		var payload struct {
			Lists ManualIPLists `json:"manualIpLists"`
		}
		if err := mcpDecodeArguments(arguments, &payload); err != nil {
			return nil, err
		}
		return a.mcpUpdateSettings(func(next *Settings) error {
			lists, err := normalizeManualIPLists(payload.Lists)
			if err != nil {
				return err
			}
			lists, _, err = resolveManualAllowlistDNS(r.Context(), lists, next.ManualIPLists)
			if err != nil {
				return err
			}
			next.ManualIPLists = lists
			next.WebProtection.BlockedIPs = manualIPListEntries(lists, "block")
			next.WebProtection.AllowedIPs = manualIPListEntries(lists, "allow")
			return nil
		})
	case "replace_external_blocklists", "refresh_external_blocklists":
		if err := mcpRequire(token, "protection:write"); err != nil {
			return nil, err
		}
		var payload struct {
			Lists ExternalBlocklists `json:"externalBlocklists"`
		}
		if name == "replace_external_blocklists" {
			if _, ok := arguments["externalBlocklists"].([]any); !ok {
				return nil, errors.New("externalBlocklists must be an array")
			}
			if err := mcpDecodeArguments(arguments, &payload); err != nil {
				return nil, err
			}
		}
		return a.mcpUpdateSettings(func(next *Settings) error {
			feeds := next.ExternalBlocklists
			if name == "replace_external_blocklists" {
				feeds = payload.Lists
			}
			feeds, err := normalizeExternalBlocklists(r.Context(), feeds)
			if err != nil {
				return err
			}
			feeds, entries, err := a.prepareExternalBlocklists(r.Context(), feeds, next.ExternalBlocklists, name == "refresh_external_blocklists", "")
			if err != nil {
				return err
			}
			next.ExternalBlocklists, next.ExternalBlockedIPs, next.ExternalBlockedIPCount = feeds, entries, len(entries)
			return nil
		})
	case "list_certificates":
		if err := mcpRequire(token, "certificates:read"); err != nil {
			return nil, err
		}
		sites, err := a.readSites()
		if err != nil {
			return nil, err
		}
		a.populateCertificateMetadata(sites)
		a.mu.Lock()
		issuers := append([]ACMEIssuer(nil), a.publicSettingsLocked().ACMEIssuers...)
		a.mu.Unlock()
		return mcpTextResult(map[string]any{"authorities": issuers, "certificates": sites}), nil
	case "replace_acme_authorities":
		if err := mcpRequire(token, "certificates:write"); err != nil {
			return nil, err
		}
		var payload struct {
			Authorities []ACMEIssuer `json:"authorities"`
		}
		if err := mcpDecodeArguments(arguments, &payload); err != nil {
			return nil, err
		}
		issuers, err := normalizeACMEIssuers(payload.Authorities)
		if err != nil {
			return nil, err
		}
		return a.mcpUpdateSettings(func(next *Settings) error {
			next.ACMEIssuers = issuers
			return validateWebInterface(next.WebInterface, issuers)
		})
	case "renew_certificate":
		if err := mcpRequire(token, "certificates:renew"); err != nil {
			return nil, err
		}
		id, err := mcpRequiredID(arguments)
		if err != nil {
			return nil, err
		}
		if strings.ContainsAny(id, "/\\?#%") {
			return nil, errors.New("invalid web host ID")
		}
		return mcpInvokeHandler(r, http.MethodPost, "/api/certificates/renew/"+id, nil, a.handleRenewCertificate)
	case "upload_root_ca":
		if err := mcpRequire(token, "certificates:upload"); err != nil {
			return nil, err
		}
		filename, _ := arguments["filename"].(string)
		certificate, _ := arguments["certificate"].(string)
		if strings.TrimSpace(filename) == "" || len(certificate) == 0 || len(certificate) > rootCAUploadLimit {
			return nil, errors.New("valid filename and certificate are required")
		}
		content, err := normalizeCertificateBundle([]byte(certificate))
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(a.caCertDir, 0o750); err != nil {
			return nil, err
		}
		filename = rootCAFilename(filename)
		file, err := os.OpenFile(filepath.Join(a.caCertDir, filename), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
		if err != nil {
			return nil, err
		}
		_, writeErr := file.Write(content)
		closeErr := file.Close()
		if writeErr != nil {
			_ = os.Remove(filepath.Join(a.caCertDir, filename))
			return nil, writeErr
		}
		if closeErr != nil {
			_ = os.Remove(filepath.Join(a.caCertDir, filename))
			return nil, closeErr
		}
		return mcpTextResult(map[string]string{"rootCaFile": "/ca-certificates/" + filename}), nil
	case "get_access_logs":
		if err := mcpRequire(token, "logs:read"); err != nil {
			return nil, err
		}
		return a.mcpAccessLogs(arguments)
	case "get_caddy_service_logs", "get_oidc_events":
		scope := "logs:service"
		if name == "get_oidc_events" {
			scope = "logs:oidc"
		}
		if err := mcpRequire(token, scope); err != nil {
			return nil, err
		}
		limit, err := mcpReportLimit(arguments, "limit", 50, 200, false)
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		var entries []LogEntry
		if name == "get_oidc_events" {
			entries = a.readOIDCAuditLogsLocked()
		} else {
			entries = a.readServiceLogsLocked()
		}
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].Time > entries[j].Time })
		if len(entries) > limit {
			entries = entries[:limit]
		}
		return mcpTextResult(map[string]any{"logs": entries}), nil
	case "get_settings":
		if err := mcpRequire(token, "settings:read"); err != nil {
			return nil, err
		}
		a.mu.Lock()
		settings := a.publicSettingsLocked()
		a.mu.Unlock()
		return mcpTextResult(mcpSafeSettings(settings)), nil
	case "update_log_settings":
		if err := mcpRequire(token, "settings:write"); err != nil {
			return nil, err
		}
		var payload struct {
			LogRetention int `json:"logRetention"`
		}
		if err := mcpDecodeArguments(arguments, &payload); err != nil {
			return nil, err
		}
		if payload.LogRetention < 25 {
			return nil, errors.New("log retention must be at least 25")
		}
		return a.mcpUpdateSettingsOnly(func(next *Settings) error { next.LogRetention = payload.LogRetention; return nil })
	case "update_client_ip_settings":
		if err := mcpRequire(token, "settings:write"); err != nil {
			return nil, err
		}
		var payload struct {
			ClientIP ClientIPSettings `json:"clientIp"`
		}
		if err := mcpDecodeArguments(arguments, &payload); err != nil {
			return nil, err
		}
		if err := normalizeClientIPSettings(&payload.ClientIP); err != nil {
			return nil, err
		}
		return a.mcpUpdateSettings(func(next *Settings) error { next.ClientIP = payload.ClientIP; return nil })
	case "update_web_interface":
		if err := mcpRequire(token, "interface:write"); err != nil {
			return nil, err
		}
		value, ok := arguments["webInterface"].(map[string]any)
		if !ok {
			return nil, errors.New("webInterface must be an object")
		}
		if _, ok := value["tlsEnabled"].(bool); !ok {
			return nil, errors.New("webInterface.tlsEnabled must be explicitly set")
		}
		var payload struct {
			WebInterface WebInterface `json:"webInterface"`
		}
		if err := mcpDecodeArguments(arguments, &payload); err != nil {
			return nil, err
		}
		return a.mcpUpdateSettings(func(next *Settings) error {
			normalizeWebInterface(&payload.WebInterface, a.caddyMode)
			if err := validateWebInterface(payload.WebInterface, next.ACMEIssuers); err != nil {
				return err
			}
			next.WebInterface = payload.WebInterface
			return nil
		})
	case "update_interface_preferences":
		if err := mcpRequire(token, "interface:write"); err != nil {
			return nil, err
		}
		var payload struct {
			AppName               *string `json:"appName"`
			HideLocalDashboardIPs *bool   `json:"hideLocalDashboardIps"`
		}
		if err := mcpDecodeArguments(arguments, &payload); err != nil {
			return nil, err
		}
		if payload.AppName == nil && payload.HideLocalDashboardIPs == nil {
			return nil, errors.New("at least one interface preference is required")
		}
		return a.mcpUpdateSettingsOnly(func(next *Settings) error {
			if payload.AppName != nil {
				if strings.TrimSpace(*payload.AppName) == "" {
					return errors.New("appName cannot be empty")
				}
				next.AppName = strings.TrimSpace(*payload.AppName)
			}
			if payload.HideLocalDashboardIPs != nil {
				next.HideLocalDashboardIPs = *payload.HideLocalDashboardIPs
			}
			return nil
		})
	case "get_auth_providers":
		if err := mcpRequire(token, "auth:read"); err != nil {
			return nil, err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		return mcpTextResult(a.publicAuthProvidersLocked()), nil
	case "update_auth_providers":
		if err := mcpRequire(token, "auth:write"); err != nil {
			return nil, err
		}
		oidc, ok := arguments["oidc"].(map[string]any)
		if !ok {
			return nil, errors.New("oidc must be an object")
		}
		if _, ok := oidc["enabled"].(bool); !ok {
			return nil, errors.New("oidc.enabled must be explicitly set")
		}
		return mcpInvokeHandler(r, http.MethodPut, "/api/auth-providers", arguments, a.handleUpdateAuthProviders)
	case "get_admin_authentication":
		if err := mcpRequire(token, "admin:read"); err != nil {
			return nil, err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		settings := a.publicSettingsLocked()
		return mcpTextResult(map[string]any{"username": settings.Username, "authEnabled": settings.AuthEnabled, "localAuthEnabled": settings.LocalAuthEnabled, "oidcAuthEnabled": settings.OIDCAuthEnabled, "oidc": settings.OIDC}), nil
	case "update_admin_authentication":
		if err := mcpRequire(token, "admin:write"); err != nil {
			return nil, err
		}
		if raw, exists := arguments["oidc"]; exists {
			oidc, ok := raw.(map[string]any)
			if !ok {
				return nil, errors.New("oidc must be an object")
			}
			if _, ok := oidc["enabled"].(bool); !ok {
				return nil, errors.New("oidc.enabled must be explicitly set")
			}
		}
		var payload struct {
			Username *string       `json:"username"`
			Password *string       `json:"password"`
			OIDC     *OIDCSettings `json:"oidc"`
		}
		if err := mcpDecodeArguments(arguments, &payload); err != nil {
			return nil, err
		}
		if payload.Username == nil && payload.Password == nil && payload.OIDC == nil {
			return nil, errors.New("at least one authentication setting is required")
		}
		return a.mcpUpdateSettingsOnly(func(next *Settings) error {
			if payload.Username != nil {
				if strings.TrimSpace(os.Getenv("CADDYMGM_ADMIN_USER")) != "" {
					return errors.New("administrator username is managed by environment")
				}
				if strings.TrimSpace(*payload.Username) == "" {
					return errors.New("username is required")
				}
				next.Username = strings.TrimSpace(*payload.Username)
			}
			if payload.Password != nil {
				if strings.TrimSpace(os.Getenv("CADDYMGM_ADMIN_PASSWORD")) != "" {
					return errors.New("administrator password is managed by environment")
				}
				if strings.TrimSpace(*payload.Password) == "" || len(*payload.Password) > 72 {
					return errors.New("password must be between 1 and 72 bytes")
				}
				next.PasswordHash = hashPassword(*payload.Password)
			}
			if payload.OIDC != nil {
				next.OIDC = normalizeOIDCSettings(*payload.OIDC, next.OIDC)
				if err := validateOIDCSettings(next.OIDC); err != nil {
					return err
				}
			}
			return nil
		})
	case "list_mcp_tokens":
		if err := mcpRequire(token, "tokens:read"); err != nil {
			return nil, err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		tokens := a.publicSettingsLocked().MCPTokens
		return mcpTextResult(map[string]any{"tokens": tokens}), nil
	case "create_mcp_token", "update_mcp_token", "revoke_mcp_token":
		if err := mcpRequire(token, "tokens:write"); err != nil {
			return nil, err
		}
		return a.mcpManageToken(token, name, arguments)
	case "get_component_versions":
		if err := mcpRequire(token, "reports:read"); err != nil {
			return nil, err
		}
		return mcpTextResult(map[string]string{"caddymgm": version, "caddy": a.currentCaddyVersion(), "go": runtime.Version()}), nil
	case "get_pending_changes":
		if err := mcpRequire(token, "reports:read"); err != nil {
			return nil, err
		}
		a.mu.Lock()
		changes, err := a.pendingConfigSummaryLocked()
		a.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return mcpTextResult(map[string]any{"pending": len(changes) > 0, "changes": changes}), nil
	case "apply_pending_changes":
		if err := mcpRequire(token, "config:apply"); err != nil {
			return nil, err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if err := a.applyPendingConfigLocked(); err != nil {
			return nil, fmt.Errorf("failed to apply pending changes: %w", err)
		}
		return mcpTextResult(map[string]any{"pending": a.hasPendingConfigLocked()}), nil
	case "get_security_report":
		if err := mcpRequire(token, "reports:read"); err != nil {
			return nil, err
		}
		return a.mcpSecurityReport(arguments)
	case "get_geo_access_report":
		if err := mcpRequire(token, "reports:read"); err != nil {
			return nil, err
		}
		return a.mcpGeoAccessReport(arguments)
	case "get_mcp_usage_report":
		if err := mcpRequire(token, "reports:read"); err != nil {
			return nil, err
		}
		return mcpTextResult(a.mcpUsageReport()), nil
	default:
		return nil, errors.New("unknown MCP tool")
	}
}

func (a *App) mcpSecurityReport(arguments map[string]any) (any, error) {
	period, _ := arguments["period"].(string)
	siteID, _ := arguments["siteId"].(string)
	eventLimit, err := mcpReportLimit(arguments, "eventLimit", 20, 100, true)
	if err != nil {
		return nil, err
	}
	overview, err := a.securityOverview(period, strings.TrimSpace(siteID), true)
	if err != nil {
		return nil, err
	}
	if eventLimit < len(overview.Events) {
		overview.Events = overview.Events[:eventLimit]
	}
	return mcpTextResult(map[string]any{
		"report":           "security",
		"period":           normalizedSecurityPeriod(period),
		"siteId":           strings.TrimSpace(siteID),
		"generatedAt":      time.Now().UTC().Format(time.RFC3339),
		"securityOverview": overview,
	}), nil
}

// mcpInvokeHandler reuses the same validation and transaction paths as the UI.
func mcpInvokeHandler(parent *http.Request, method, path string, payload any, handler http.HandlerFunc) (any, error) {
	var body []byte
	var err error
	if payload != nil {
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(parent.Context(), method, path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	if rec.Code < 200 || rec.Code >= 300 {
		var response struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &response)
		if response.Error == "" {
			response.Error = http.StatusText(rec.Code)
		}
		return nil, fmt.Errorf("operation failed (%d): %s", rec.Code, response.Error)
	}
	var response any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			return nil, err
		}
	}
	return mcpTextResult(response), nil
}

func (a *App) mcpManageToken(caller MCPToken, operation string, arguments map[string]any) (any, error) {
	var payload struct {
		ID     string   `json:"id"`
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	if err := mcpDecodeArguments(arguments, &payload); err != nil {
		return nil, err
	}
	if operation != "create_mcp_token" && (strings.TrimSpace(payload.ID) == "" || payload.ID == caller.ID) {
		return nil, errors.New("a different token ID is required")
	}
	if operation != "revoke_mcp_token" {
		payload.Name = strings.TrimSpace(payload.Name)
		if payload.Name == "" || len(payload.Name) > 80 {
			return nil, errors.New("token name must be between 1 and 80 characters")
		}
		var err error
		payload.Scopes, err = normalizeMCPScopes(payload.Scopes)
		if err != nil {
			return nil, err
		}
		for _, scope := range payload.Scopes {
			if !mcpScopeAllowed(caller, scope) {
				return nil, fmt.Errorf("cannot delegate permission %s", scope)
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	previous := append([]MCPToken(nil), a.settings.MCPTokens...)
	if operation == "create_mcp_token" {
		secret := secureRandomHex(32)
		hash := sha256.Sum256([]byte(secret))
		created := MCPToken{ID: newID(), Name: payload.Name, TokenHash: fmt.Sprintf("%x", hash), Scopes: payload.Scopes, CreatedAt: time.Now().UTC().Format(time.RFC3339)}
		a.settings.MCPTokens = append(a.settings.MCPTokens, created)
		if err := a.saveSettingsLocked(); err != nil {
			a.settings.MCPTokens = previous
			return nil, err
		}
		created.TokenHash = ""
		return mcpTextResult(map[string]any{"token": secret, "metadata": created}), nil
	}
	for index, target := range a.settings.MCPTokens {
		if target.ID != payload.ID {
			continue
		}
		for _, scope := range target.Scopes {
			if !mcpScopeAllowed(caller, scope) {
				return nil, fmt.Errorf("cannot manage token with permission %s", scope)
			}
		}
		if operation == "revoke_mcp_token" {
			a.settings.MCPTokens = append(a.settings.MCPTokens[:index], a.settings.MCPTokens[index+1:]...)
		} else {
			a.settings.MCPTokens[index].Name = payload.Name
			a.settings.MCPTokens[index].Scopes = payload.Scopes
		}
		if err := a.saveSettingsLocked(); err != nil {
			a.settings.MCPTokens = previous
			return nil, err
		}
		return mcpTextResult(map[string]any{"id": payload.ID, "updated": operation == "update_mcp_token", "revoked": operation == "revoke_mcp_token"}), nil
	}
	return nil, errors.New("token not found")
}

func (a *App) mcpGeoAccessReport(arguments map[string]any) (any, error) {
	limit, err := mcpReportLimit(arguments, "limit", 25, 200, false)
	if err != nil {
		return nil, err
	}
	report, err := a.geoMapReport()
	if err != nil {
		return nil, err
	}
	if len(report.TopIPs) > limit {
		report.TopIPs = report.TopIPs[:limit]
	}
	if len(report.Locations) > limit {
		report.Locations = report.Locations[:limit]
	}
	for index := range report.Locations {
		if len(report.Locations[index].IPs) > 10 {
			report.Locations[index].IPs = report.Locations[index].IPs[:10]
		}
	}
	return mcpTextResult(map[string]any{"report": "geo_access", "generatedAt": time.Now().UTC().Format(time.RFC3339), "geoAccess": report}), nil
}

func mcpReportLimit(arguments map[string]any, name string, fallback, maximum int, allowZero bool) (int, error) {
	raw, found := arguments[name]
	if !found {
		return fallback, nil
	}
	value, ok := raw.(float64)
	if !ok || value != float64(int(value)) {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	limit := int(value)
	minimum := 1
	if allowZero {
		minimum = 0
	}
	if limit < minimum || limit > maximum {
		return 0, fmt.Errorf("%s must be between %d and %d", name, minimum, maximum)
	}
	return limit, nil
}

func normalizedSecurityPeriod(period string) string {
	if strings.TrimSpace(period) == "" {
		return "1d"
	}
	return period
}

func (a *App) mcpUsageReport() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	requests, successful, bytes := len(a.settings.MCPRequests), 0, 0
	byTool := map[string]int{}
	for _, request := range a.settings.MCPRequests {
		if request.Success {
			successful++
		}
		bytes += request.Bytes
		byTool[request.Tool]++
	}
	recent := append([]MCPRequestRecord(nil), a.settings.MCPRequests...)
	return map[string]any{"requests": requests, "successful": successful, "failed": requests - successful, "responseBytes": bytes, "byTool": byTool, "recent": recent}
}

func mcpRequiredID(arguments map[string]any) (string, error) {
	id, _ := arguments["id"].(string)
	id = strings.TrimSpace(id)
	if id == "" {
		return "", errors.New("id is required")
	}
	return id, nil
}

func (a *App) mcpSiteByID(id string) (Site, error) {
	sites, err := a.readSites()
	if err != nil {
		return Site{}, err
	}
	for _, site := range sites {
		if site.ID == id {
			return site, nil
		}
	}
	return Site{}, errors.New("web host not found")
}

func (a *App) mcpCreateSite(arguments map[string]any) (any, error) {
	var payload struct {
		Site sitePayload `json:"site"`
	}
	if err := mcpDecodeArguments(arguments, &payload); err != nil {
		return nil, err
	}
	site := payload.Site.site(newID(), true)
	if err := normalizeSite(&site); err != nil {
		return nil, err
	}
	if err := prepareBasicAuth(&site, nil); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	sites, head, tail, err := a.load()
	if err != nil {
		return nil, err
	}
	if err := a.validateSiteLocked(site); err != nil {
		return nil, err
	}
	if duplicateSiteAddress(site.Address, sites, "") {
		return nil, errors.New("a web host with this address already exists")
	}
	site.ID = uniqueSiteID(site.Address, sites, "")
	sites = append(sites, site)
	if err := a.stageCaddyConfigLocked(head, sites, tail); err != nil {
		return nil, err
	}
	a.addLogLocked(site, "created via MCP", "Web host created; pending apply")
	a.populateSiteCertificateMetadata(&site)
	return mcpTextResult(map[string]any{"site": site, "pending": true}), nil
}

func (a *App) mcpUpdateSite(arguments map[string]any) (any, error) {
	id, err := mcpRequiredID(arguments)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Site sitePayload `json:"site"`
	}
	if err := mcpDecodeArguments(arguments, &payload); err != nil {
		return nil, err
	}
	updated := payload.Site.site(id, false)
	if err := normalizeSite(&updated); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	sites, head, tail, err := a.load()
	if err != nil {
		return nil, err
	}
	var existing *Site
	for i := range sites {
		if sites[i].ID == id {
			existing = &sites[i]
			break
		}
	}
	if existing == nil {
		return nil, errors.New("web host not found")
	}
	if err := prepareBasicAuth(&updated, existing); err != nil {
		return nil, err
	}
	if err := a.validateSiteLocked(updated); err != nil {
		return nil, err
	}
	if duplicateSiteAddress(updated.Address, sites, id) {
		return nil, errors.New("a web host with this address already exists")
	}
	for i := range sites {
		if sites[i].ID == id {
			updated.ID = uniqueSiteID(updated.Address, sites, id)
			sites[i] = updated
			break
		}
	}
	if err := a.stageCaddyConfigLocked(head, sites, tail); err != nil {
		return nil, err
	}
	a.addLogLocked(updated, "updated via MCP", "Web host updated; pending apply")
	a.populateSiteCertificateMetadata(&updated)
	return mcpTextResult(map[string]any{"site": updated, "pending": true}), nil
}

func (a *App) mcpSetSiteEnabled(arguments map[string]any) (any, error) {
	id, err := mcpRequiredID(arguments)
	if err != nil {
		return nil, err
	}
	enabled, ok := arguments["enabled"].(bool)
	if !ok {
		return nil, errors.New("enabled must be a boolean")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	sites, head, tail, err := a.load()
	if err != nil {
		return nil, err
	}
	var changed *Site
	for i := range sites {
		if sites[i].ID == id {
			sites[i].Enabled = enabled
			changed = &sites[i]
			break
		}
	}
	if changed == nil {
		return nil, errors.New("web host not found")
	}
	if err := a.stageCaddyConfigLocked(head, sites, tail); err != nil {
		return nil, err
	}
	a.addLogLocked(*changed, "enabled via MCP", "Web host state changed; pending apply")
	return mcpTextResult(map[string]any{"site": *changed, "pending": true}), nil
}

func (a *App) mcpDeleteSite(arguments map[string]any) (any, error) {
	id, err := mcpRequiredID(arguments)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	sites, head, tail, err := a.load()
	if err != nil {
		return nil, err
	}
	next := make([]Site, 0, len(sites)-1)
	var removed *Site
	for i := range sites {
		if sites[i].ID == id {
			copy := sites[i]
			removed = &copy
			continue
		}
		next = append(next, sites[i])
	}
	if removed == nil {
		return nil, errors.New("web host not found")
	}
	if err := a.stageCaddyConfigLocked(head, next, tail); err != nil {
		return nil, err
	}
	a.addLogLocked(*removed, "deleted via MCP", "Web host deleted; pending apply")
	return mcpTextResult(map[string]any{"deleted": id, "pending": true}), nil
}

// mcpUpdateSettings changes settings that affect the generated Caddyfile. It
// deliberately stages, rather than loads, the new configuration.
func (a *App) mcpUpdateSettings(mutate func(*Settings) error) (any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.settings
	if err := mutate(&next); err != nil {
		return nil, err
	}
	sites, head, tail, err := a.load()
	if err != nil {
		return nil, err
	}
	previous := a.settings
	previousFile, err := json.MarshalIndent(previous, "", "  ")
	if err != nil {
		return nil, err
	}
	a.settings = next
	if err := a.saveSettingsLocked(); err != nil {
		a.settings = previous
		return nil, err
	}
	if err := a.stageCaddyConfigLocked(head, sites, tail); err != nil {
		a.settings = previous
		_ = writeFileAtomically(a.settingsPath, append(previousFile, '\n'), 0o600)
		return nil, fmt.Errorf("unable to stage settings change: %w", err)
	}
	return mcpTextResult(map[string]any{"pending": true, "settings": mcpSafeSettings(a.publicSettingsLocked())}), nil
}

// mcpUpdateSettingsOnly is for settings that do not change Caddy's runtime
// configuration and must therefore not create an unnecessary pending reload.
func (a *App) mcpUpdateSettingsOnly(mutate func(*Settings) error) (any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.settings
	if err := mutate(&next); err != nil {
		return nil, err
	}
	previous := a.settings
	a.settings = next
	if err := a.saveSettingsLocked(); err != nil {
		a.settings = previous
		return nil, err
	}
	a.trimLogsLocked()
	return mcpTextResult(map[string]any{"pending": a.hasPendingConfigLocked(), "settings": mcpSafeSettings(a.publicSettingsLocked())}), nil
}

func (a *App) mcpAccessLogs(arguments map[string]any) (any, error) {
	siteID, err := mcpRequiredID(map[string]any{"id": arguments["siteId"]})
	if err != nil {
		return nil, errors.New("siteId is required")
	}
	limit := 50
	if raw, ok := arguments["limit"].(float64); ok {
		limit = int(raw)
	}
	if limit < 1 || limit > 200 {
		return nil, errors.New("limit must be between 1 and 200")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	sites, _, _, err := a.load()
	if err != nil {
		return nil, err
	}
	found := false
	for _, site := range sites {
		if site.ID == siteID {
			found = true
			break
		}
	}
	if !found {
		return nil, errors.New("web host not found")
	}
	entries := a.readAccessLogsLocked(siteID, sites)
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Time > entries[j].Time })
	if len(entries) > limit {
		entries = entries[:limit]
	}
	return mcpTextResult(map[string]any{"logs": entries}), nil
}

func mcpSafeSettings(settings Settings) map[string]any {
	return map[string]any{
		"appName": settings.AppName, "logRetention": settings.LogRetention,
		"hideLocalDashboardIps": settings.HideLocalDashboardIPs, "clientIp": settings.ClientIP,
		"caddyMode": settings.CaddyMode, "webInterface": settings.WebInterface,
		"pendingChanges": settings.PendingChanges,
	}
}

func mcpScopeAllowed(token MCPToken, scope string) bool {
	for _, current := range token.Scopes {
		if current == scope {
			return true
		}
	}
	return false
}

func (a *App) recordMCPRequest(tokenID, method string, params map[string]any, success bool, result any) {
	tool := method
	if method == "tools/call" {
		if name, ok := params["name"].(string); ok && name != "" {
			tool = name
		}
	}
	content, _ := json.Marshal(result)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.settings.MCPRequests = append(a.settings.MCPRequests, MCPRequestRecord{Time: time.Now().UTC().Format(time.RFC3339), TokenID: tokenID, Tool: tool, Success: success, Bytes: len(content)})
	if len(a.settings.MCPRequests) > 10000 {
		a.settings.MCPRequests = a.settings.MCPRequests[len(a.settings.MCPRequests)-10000:]
	}
	_ = a.saveSettingsLocked()
}

func mcpTextResult(value any) map[string]any {
	content, _ := json.Marshal(value)
	return map[string]any{"content": []map[string]string{{"type": "text", "text": string(content)}}}
}
