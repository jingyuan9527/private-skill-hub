package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"private-skill-hub/internal/config"
	"private-skill-hub/internal/store"
)

const (
	mcpEndpointPath    = "/mcp"
	mcpDefaultProtocol = "2025-06-18"
	mcpLegacyProtocol  = "2025-03-26"
	mcpKeyPrefix       = "mcp_"
	mcpKeyRandomBytes  = 32
	mcpServerName      = "private-skill-hub"
	mcpServerVersion   = "1.0"
	mcpProtocolJSONRPC = "2.0"
)

// mcpRequestBodyLimit derives the HTTP body cap from the configured import
// limits so an Agent can send attachments that the Skill package validation
// itself accepts. Base64 encoding expands bytes by roughly 4/3 and text/JSON
// escaping adds more, so allow 1.5x the largest configured limit plus 2 MiB
// of envelope/escaping headroom, with a 4 MiB floor for ordinary calls.
func mcpRequestBodyLimit(limits config.ImportLimits) int64 {
	largest := limits.MaxFileBytes
	if limits.MaxTotalBytes > largest {
		largest = limits.MaxTotalBytes
	}
	limit := largest + largest/2 + 2<<20
	if limit < 4<<20 {
		limit = 4 << 20
	}
	return limit
}

type mcpKeyJSON struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CreatedAt  string `json:"createdAt"`
	LastUsedAt string `json:"lastUsedAt"`
	RevokedAt  string `json:"revokedAt"`
	Key        string `json:"key,omitempty"`
}

func mcpKeyFromStore(key store.MCPKey) mcpKeyJSON {
	return mcpKeyJSON{ID: key.ID, Name: key.Name, CreatedAt: key.CreatedAt, LastUsedAt: key.LastUsedAt, RevokedAt: key.RevokedAt}
}

func (s *Server) appListMCPKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.store.ListMCPKeys(r.Context())
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法读取 MCP Key")
		return
	}
	result := make([]mcpKeyJSON, 0, len(keys))
	for _, key := range keys {
		result = append(result, mcpKeyFromStore(key))
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"keys": result})
}

func (s *Server) appCreateMCPKey(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name string `json:"name"`
	}
	if err := decodeAppJSON(r, &input, 8<<10); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法读取 MCP Key 名称")
		return
	}
	name, err := store.ValidateMCPKeyName(input.Name)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, "名称需为 1-80 个字符")
		return
	}
	id, err := randomToken()
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法创建 MCP Key")
		return
	}
	raw, err := mcpKeySecret()
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法创建 MCP Key")
		return
	}
	key, err := s.store.CreateMCPKey(r.Context(), id, name, mcpKeyHash(raw), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法保存 MCP Key")
		return
	}
	writeAppJSON(w, http.StatusCreated, mcpKeyJSON{
		ID: key.ID, Name: key.Name, CreatedAt: key.CreatedAt, LastUsedAt: key.LastUsedAt, RevokedAt: key.RevokedAt, Key: raw,
	})
}

func (s *Server) appRevokeMCPKey(w http.ResponseWriter, r *http.Request) {
	err := s.store.RevokeMCPKey(r.Context(), r.PathValue("id"), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		writeAppError(w, http.StatusNotFound, "MCP Key 不存在")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// mcpKeySecret returns a high-entropy capability secret with the fixed
// mcp_ prefix. Only the SHA-256 hash is ever persisted.
func mcpKeySecret() (string, error) {
	random := make([]byte, mcpKeyRandomBytes)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return mcpKeyPrefix + base64.RawURLEncoding.EncodeToString(random), nil
}

func mcpKeyHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func (s *Server) mcpEndpoint(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "仅支持 POST", http.StatusMethodNotAllowed)
		return
	}
	_, ok, err := s.authenticateMCP(r)
	if err != nil {
		writeMCPHTTPError(w, http.StatusInternalServerError, "无法校验 MCP Key")
		return
	}
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="skill-vault-mcp"`)
		writeMCPHTTPError(w, http.StatusUnauthorized, "需要有效的 MCP Bearer Key")
		return
	}

	body, err := readLimitedBody(r.Body, mcpRequestBodyLimit(s.config.ImportLimits))
	if err != nil {
		writeMCPHTTPError(w, http.StatusRequestEntityTooLarge, "MCP 请求过大")
		return
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		writeMCPRPCError(w, http.StatusBadRequest, nil, -32600, "Invalid Request")
		return
	}
	var request mcpRequest
	if err := json.Unmarshal(body, &request); err != nil {
		writeMCPRPCError(w, http.StatusBadRequest, nil, -32700, "Parse error")
		return
	}
	if request.JSONRPC != mcpProtocolJSONRPC || request.Method == "" {
		writeMCPRPCError(w, http.StatusBadRequest, request.ID, -32600, "Invalid Request")
		return
	}

	if request.ID == nil {
		// JSON-RPC notifications (such as notifications/initialized and
		// notifications/cancelled) have no response body.
		if request.Method == "notifications/initialized" || request.Method == "notifications/cancelled" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeMCPRPCError(w, http.StatusNotFound, nil, -32601, "Method not found")
		return
	}

	switch request.Method {
	case "initialize":
		s.mcpInitialize(w, request)
	case "ping":
		writeMCPResult(w, request.ID, map[string]any{})
	case "tools/list":
		writeMCPResult(w, request.ID, map[string]any{"tools": mcpToolDefinitions()})
	case "tools/call":
		s.mcpCallTool(w, r, request)
	default:
		writeMCPRPCError(w, http.StatusNotFound, request.ID, -32601, "Method not found")
	}
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

func writeMCPJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeMCPResult(w http.ResponseWriter, id json.RawMessage, result any) {
	writeMCPJSON(w, http.StatusOK, mcpRPCResponse{JSONRPC: mcpProtocolJSONRPC, ID: id, Result: result})
}

func writeMCPRPCError(w http.ResponseWriter, status int, id json.RawMessage, code int, message string) {
	if id == nil {
		id = json.RawMessage("null")
	}
	writeMCPJSON(w, status, mcpRPCResponse{JSONRPC: mcpProtocolJSONRPC, ID: id, Error: &mcpRPCError{Code: code, Message: message}})
}

func writeMCPHTTPError(w http.ResponseWriter, status int, message string) {
	writeMCPJSON(w, status, map[string]string{"error": message})
}

func (s *Server) authenticateMCP(r *http.Request) (store.MCPKey, bool, error) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" || !strings.HasPrefix(strings.ToLower(header), "bearer ") {
		return store.MCPKey{}, false, nil
	}
	raw := strings.TrimSpace(header[len("Bearer "):])
	if !strings.HasPrefix(raw, mcpKeyPrefix) {
		return store.MCPKey{}, false, nil
	}
	key, ok, err := s.store.AuthenticateMCPKey(r.Context(), mcpKeyHash(raw))
	if err != nil {
		return store.MCPKey{}, false, err
	}
	if !ok {
		return store.MCPKey{}, false, nil
	}
	return key, true, nil
}

func (s *Server) mcpInitialize(w http.ResponseWriter, request mcpRequest) {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(request.Params, &params)
	protocol := mcpDefaultProtocol
	if params.ProtocolVersion == mcpLegacyProtocol {
		protocol = mcpLegacyProtocol
	}
	writeMCPResult(w, request.ID, map[string]any{
		"protocolVersion": protocol,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo": map[string]any{
			"name":    mcpServerName,
			"version": mcpServerVersion,
		},
	})
}

func (s *Server) mcpCallTool(w http.ResponseWriter, r *http.Request, request mcpRequest) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(request.Params, &params); err != nil || params.Name == "" {
		writeMCPRPCError(w, http.StatusBadRequest, request.ID, -32602, "Invalid params")
		return
	}
	arguments := params.Arguments
	if len(arguments) == 0 || string(arguments) == "null" {
		arguments = json.RawMessage("{}")
	}
	result, known, err := s.callMCPTool(r.Context(), params.Name, arguments)
	if !known {
		writeMCPRPCError(w, http.StatusNotFound, request.ID, -32602, "Unknown tool: "+params.Name)
		return
	}
	if err != nil {
		if errors.Is(err, errMCPInvalidArguments) {
			writeMCPRPCError(w, http.StatusBadRequest, request.ID, -32602, "Invalid params: "+err.Error())
			return
		}
		writeMCPToolResult(w, request.ID, map[string]any{
			"error": map[string]any{"message": err.Error()},
		}, true)
		return
	}
	writeMCPToolResult(w, request.ID, result, false)
}

func writeMCPToolResult(w http.ResponseWriter, id json.RawMessage, structured map[string]any, isError bool) {
	text, err := json.Marshal(structured)
	if err != nil {
		text = []byte("{}")
	}
	result := map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(text)}},
		"structuredContent": structured,
	}
	if isError {
		result["isError"] = true
	}
	writeMCPResult(w, id, result)
}
