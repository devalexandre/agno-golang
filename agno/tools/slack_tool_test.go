package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/slack-go/slack"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestSlackTool(t *testing.T, mux *http.ServeMux) (*SlackTool, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	tool := NewSlackTool("test-token")
	tool.client = slack.New("test-token", slack.OptionAPIURL(server.URL+"/"))
	return tool, server
}

func TestSlackUploadFile(t *testing.T) {
	for name, tc := range map[string]struct{ info, url string }{
		"with files:read":    {`{"ok":true,"file":{"id":"F1","url_private":"https://files/F1"}}`, "https://files/F1"},
		"without files:read": {`{"ok":false,"error":"missing_scope"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			const content = "olá, relatório"
			var length, uploaded, channel, files, comment string

			mux := http.NewServeMux()
			tool, server := newTestSlackTool(t, mux)
			mux.HandleFunc("/files.getUploadURLExternal", func(w http.ResponseWriter, r *http.Request) {
				length = r.FormValue("length")
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "upload_url": server.URL + "/upload", "file_id": "F1"})
			})
			mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
				if f, _, err := r.FormFile("file"); err == nil {
					data, _ := io.ReadAll(f)
					uploaded = string(data)
				}
			})
			mux.HandleFunc("/files.completeUploadExternal", func(w http.ResponseWriter, r *http.Request) {
				channel, files, comment = r.FormValue("channel_id"), r.FormValue("files"), r.FormValue("initial_comment")
				_, _ = io.WriteString(w, `{"ok":true,"files":[{"id":"F1","title":"report.txt"}]}`)
			})
			mux.HandleFunc("/files.info", func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.info)
			})

			out, err := tool.uploadFile(context.Background(), map[string]interface{}{
				"channels": "C1", "content": content, "filename": "report.txt", "initial_comment": "segue",
			})
			require.NoError(t, err)

			assert.Equal(t, "16", length, "the size is in bytes")
			assert.Equal(t, content, uploaded)
			assert.Equal(t, "C1", channel)
			assert.Equal(t, "segue", comment)
			assert.JSONEq(t, `[{"id":"F1","title":"report.txt"}]`, files)

			var result struct {
				Success bool
				File    struct{ ID, Name, URL string }
			}
			require.NoError(t, json.Unmarshal([]byte(out), &result))
			assert.True(t, result.Success)
			assert.Equal(t, "F1", result.File.ID)
			assert.Equal(t, "report.txt", result.File.Name)
			assert.Equal(t, tc.url, result.File.URL)
		})
	}
}

func TestSlackGetReactions(t *testing.T) {
	mux := http.NewServeMux()
	tool, _ := newTestSlackTool(t, mux)
	mux.HandleFunc("/reactions.get", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"type":"message","channel":"C1","message":{"ts":"1.2","reactions":[{"name":"tada","count":2,"users":["U1","U2"]}]}}`)
	})

	out, err := tool.getReactions(context.Background(), map[string]interface{}{"channel": "C1", "timestamp": "1.2"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"success":true,"count":1,"reactions":[{"name":"tada","count":2,"users":["U1","U2"]}]}`, out)
}
