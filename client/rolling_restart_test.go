package axonopsClient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestUpdateRollingRestartSettings_RequestShape(t *testing.T) {
	var method, uri string
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, uri = r.Method, r.URL.RequestURI()
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	err := newTestClient(t, server).UpdateRollingRestartSettings(context.Background(), "cassandra", "my cluster", RollingRestartSettings{
		RestartScript:          "echo 'a'\n",
		DCParallelism:          1,
		RackParallelism:        2,
		NodeParallelism:        3,
		ScriptExecutionTimeout: "5m",
	})
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPut || !strings.HasSuffix(uri, "/cassandra/my%20cluster") || !strings.Contains(uri, "/api/v1/rollingRestartSettings/") {
		t.Errorf("unexpected request %s %s", method, uri)
	}
	want := map[string]any{
		"restartScript":          "echo 'a'\n",
		"DCParallelism":          float64(1),
		"rackParallelism":        float64(2),
		"nodeParallelism":        float64(3),
		"scriptExecutionTimeout": "5m",
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body = %v, want %v", body, want)
	}
}

func TestGetRollingRestartSettings_DecodesServerResponse(t *testing.T) {
	server, _ := stubServer(t, http.StatusOK, `{"restartScript":"s","healthCheckTimeout":"","DCParallelism":1,"rackParallelism":2,"nodeParallelism":3,"scriptExecutionTimeout":"5m"}`)
	got, err := newTestClient(t, server).GetRollingRestartSettings(context.Background(), "dse", "c")
	if err != nil {
		t.Fatal(err)
	}
	want := RollingRestartSettings{RestartScript: "s", DCParallelism: 1, RackParallelism: 2, NodeParallelism: 3, ScriptExecutionTimeout: "5m"}
	if *got != want {
		t.Errorf("got %+v, want %+v", *got, want)
	}
}

func TestRollingRestartSettings_Errors(t *testing.T) {
	ctx := context.Background()
	denied, _ := stubServer(t, http.StatusForbidden, `{"error":"denied"}`)
	if _, err := newTestClient(t, denied).GetRollingRestartSettings(ctx, "cassandra", "c"); err == nil || !strings.Contains(err.Error(), "status 403") {
		t.Errorf("get: want status 403 error, got %v", err)
	}
	if err := newTestClient(t, denied).UpdateRollingRestartSettings(ctx, "cassandra", "c", RollingRestartSettings{}); err == nil || !strings.Contains(err.Error(), "status 403") {
		t.Errorf("update: want status 403 error, got %v", err)
	}

	for _, body := range []string{`not json`, `null`} {
		server, _ := stubServer(t, http.StatusOK, body)
		if _, err := newTestClient(t, server).GetRollingRestartSettings(ctx, "cassandra", "c"); err == nil {
			t.Errorf("body %q: want an error", body)
		}
	}
}
