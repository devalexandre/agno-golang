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

// Every method must be callable the way an agent calls it: by name, through
// Execute, with JSON arguments.
func TestSlackExecuteEveryMethod(t *testing.T) {
	mux := http.NewServeMux()
	tool, server := newTestSlackTool(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"upload_url":"`+server.URL+`/upload","file_id":"F1","files":[{"id":"F1"}],
			"channel":{"id":"C1"},"user":{"id":"U1"},"file":{"id":"F1"},"type":"message","message":{}}`)
	})
	// These methods answer with "channel" as a string.
	for _, path := range []string{"/chat.postMessage", "/chat.update", "/chat.delete", "/reactions.get"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"1.2","type":"message","message":{"ts":"1.2"}}`)
		})
	}
	mux.HandleFunc("/search.messages", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"messages":{},"files":{}}`)
	})
	mux.HandleFunc("/search.files", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"messages":{},"files":{}}`)
	})

	input := json.RawMessage(`{"channel":"C1","channels":"C1","text":"hi","timestamp":"1.2","thread_ts":"1.2",
		"name":"general","user":"U1","users":["U1"],"topic":"t","purpose":"p","content":"c","filename":"f.txt",
		"title":"t","file":"F1","emoji":"tada","query":"q","count":5,"limit":5}`)

	methods := tool.GetMethods()
	require.Len(t, methods, 28)
	for name := range methods {
		out, err := tool.Execute(name, input)
		if assert.NoError(t, err, name) {
			assert.Contains(t, out, `"success":true`, name)
		}
	}
}

func TestSlackExecuteArguments(t *testing.T) {
	var limit, archived string
	mux := http.NewServeMux()
	tool, _ := newTestSlackTool(t, mux)
	mux.HandleFunc("/conversations.list", func(w http.ResponseWriter, r *http.Request) {
		limit, archived = r.FormValue("limit"), r.FormValue("exclude_archived")
		_, _ = io.WriteString(w, `{"ok":true,"channels":[{"id":"C1","name":"general"}]}`)
	})

	// Omitted values keep the defaults.
	out, err := tool.Execute("slack_listChannels", json.RawMessage(`{}`))
	require.NoError(t, err)
	assert.Contains(t, out, "general")
	assert.Equal(t, "100", limit)
	assert.Equal(t, "true", archived)

	_, err = tool.Execute("slack_listChannels", json.RawMessage(`{"limit":"7"}`))
	require.NoError(t, err)
	assert.Equal(t, "7", limit)

	_, err = tool.Execute("slack_sendMessage", json.RawMessage(`{"channel":"C1"}`))
	assert.ErrorContains(t, err, "text is required")
}
