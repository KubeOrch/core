package terminalruntime

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// Three actual release-mode Core instances share the disposable Mongo database.
// The fixture resource comes from an actual Pod synchronized from explicit kind.
func TestActualCoreCrossInstanceTicketAndKubernetesExec(t *testing.T) {
	path := os.Getenv("KUBEORCH_RUNTIME_FIXTURE")
	if path == "" {
		t.Skip("set KUBEORCH_RUNTIME_FIXTURE for actual local Core/kind acceptance")
	}
	var fixture struct {
		Resource string `json:"terminal_resource"`
		Admin    struct {
			Token string `json:"token"`
		} `json:"admin"`
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.NotEmpty(t, fixture.Resource)
	client := &http.Client{Timeout: 10 * time.Second}
	issue := func(port string, expected int) string {
		t.Helper()
		request, err := http.NewRequest("POST", "http://127.0.0.1:"+port+"/v1/api/resources/"+fixture.Resource+"/exec/terminal/ticket", bytes.NewBufferString(`{"method":"exec"}`))
		require.NoError(t, err)
		request.Header.Set("Authorization", "Bearer "+fixture.Admin.Token)
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		require.NoError(t, err)
		defer func() { _ = response.Body.Close() }()
		require.Equal(t, expected, response.StatusCode)
		if expected != 201 {
			return ""
		}
		var value struct {
			Ticket string `json:"ticket"`
		}
		require.NoError(t, json.NewDecoder(response.Body).Decode(&value))
		return value.Ticket
	}
	ticket := issue("31013", 201)
	response, err := client.Get("http://127.0.0.1:31016/v1/api/resources/" + fixture.Resource + "?ticket=" + ticket)
	require.NoError(t, err)
	require.Equal(t, 401, response.StatusCode)
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	address := func(port string) string {
		return "ws://127.0.0.1:" + port + "/v1/api/resources/" + fixture.Resource + "/exec/terminal?ticket=" + ticket
	}
	connection, upgrade, err := websocket.DefaultDialer.Dial(address("31016"), http.Header{"Origin": {"http://localhost:31014"}})
	require.NoError(t, err)
	require.Equal(t, 101, upgrade.StatusCode)
	defer func() { _ = connection.Close() }()
	require.NoError(t, connection.SetReadDeadline(time.Now().Add(15*time.Second)))
	require.NoError(t, connection.WriteJSON(map[string]any{"type": "input", "data": "printf '\\nKUBEORCH_TERMINAL_ACCEPTANCE\\n'\n"}))
	pattern := regexp.MustCompile(`\r?\nKUBEORCH_TERMINAL_ACCEPTANCE\r?\n`)
	output := ""
	for !pattern.MatchString(output) {
		var message struct {
			Type string `json:"type"`
			Data string `json:"data"`
		}
		require.NoError(t, connection.ReadJSON(&message))
		require.NotEqual(t, "error", message.Type, "actual Kubernetes exec failed")
		if message.Type == "output" {
			output += message.Data
		}
	}
	_ = connection.Close()
	replayed, rejection, err := websocket.DefaultDialer.Dial(address("31013"), http.Header{"Origin": {"http://localhost:31014"}})
	if replayed != nil {
		_ = replayed.Close()
	}
	require.Error(t, err)
	require.NotNil(t, rejection)
	require.Equal(t, 401, rejection.StatusCode)
	_ = rejection.Body.Close()
	issue("31015", 403)
	t.Log("Core A issued, Core B consumed and executed in real kind Pod, Core A rejected replay, hosted Core denied issuance")
}
