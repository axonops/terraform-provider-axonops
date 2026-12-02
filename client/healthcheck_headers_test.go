package axonopsClient

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestHeaderLists_SingleElementLists(t *testing.T) {
	got, err := json.Marshal(HTTPHealthcheck{Headers: HeaderLists(map[string]string{"Accept": "application/json"})})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Headers map[string][]string `json:"headers"`
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatalf("server shape map[string][]string not accepted: %v (%s)", err, got)
	}
	if v := doc.Headers["Accept"]; len(v) != 1 || v[0] != "application/json" {
		t.Fatalf("unexpected headers: %v", doc.Headers)
	}
}

func TestHeaderLists_EmptyOmitted(t *testing.T) {
	for name, in := range map[string]map[string]string{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			got, err := json.Marshal(HTTPHealthcheck{Headers: HeaderLists(in)})
			if err != nil {
				t.Fatal(err)
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(got, &raw); err != nil {
				t.Fatal(err)
			}
			if _, ok := raw["headers"]; ok {
				t.Fatalf("headers should be omitted: %s", got)
			}
		})
	}
}

func TestJoinHeaders(t *testing.T) {
	cases := map[string]struct {
		in   map[string][]string
		want map[string]string
	}{
		"single":      {map[string][]string{"Accept": {"application/json"}}, map[string]string{"Accept": "application/json"}},
		"multi value": {map[string][]string{"Accept": {"a", "b"}}, map[string]string{"Accept": "a, b"}},
		"empty list":  {map[string][]string{"Accept": {}}, map[string]string{"Accept": ""}},
		"nil":         {nil, map[string]string{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := JoinHeaders(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Update and Delete PUT back the whole document, so checks managed elsewhere
// must keep their multi-value headers unchanged.
func TestHTTPHealthcheck_MultiValueHeadersRoundTrip(t *testing.T) {
	in := `{"httpchecks":[{"name":"other","http":"http://x","headers":{"Accept":["a","b"]}}]}`
	var doc HealthchecksResponse
	if err := json.Unmarshal([]byte(in), &doc); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"headers":{"Accept":["a","b"]}`) {
		t.Fatalf("multi-value header not preserved: %s", out)
	}
}

func TestHTTPHealthcheck_UnmarshalStringHeaderRejected(t *testing.T) {
	var hc HTTPHealthcheck
	if err := json.Unmarshal([]byte(`{"headers":{"Accept":"text/plain"}}`), &hc); err == nil {
		t.Fatal("expected error for non-list header value")
	}
}

func TestRedactBody_HealthcheckURLAndHeaders(t *testing.T) {
	body := []byte(`{"httpchecks":[{"name":"n","http":"https://user:pass@host/health","headers":{"Authorization":["Bearer x"]}}]}`)
	got := redactBody(body)
	for _, leak := range []string{"user:pass", "Bearer x"} {
		if strings.Contains(got, leak) {
			t.Fatalf("redacted body still contains %q: %s", leak, got)
		}
	}
	if !strings.Contains(got, `"name":"n"`) {
		t.Fatalf("httpchecks list should not be redacted as a whole: %s", got)
	}
}
