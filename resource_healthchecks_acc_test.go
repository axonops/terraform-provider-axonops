package main

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccHealthchecks_parallelCreatesAllPersist creates several healthchecks
// of mixed types (http, tcp, shell) on the same cluster within a single
// apply. Since all three types share one document server-side
// (GetHealthchecks/UpdateHealthchecks), concurrent Terraform creates race on
// a read-modify-write unless serialized (see cluster_lock.go). This verifies
// none of the three silently clobbers the others.
func TestAccHealthchecks_parallelCreatesAllPersist(t *testing.T) {
	srv := newAccTestServer(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccProviderConfig(srv.URL()) + `
resource "axonops_healthcheck_http" "h" {
  cluster_name = "ccluster"
  cluster_type = "cassandra"
  name         = "http-check"
  url          = "http://localhost:8080/health"
  # A non-empty headers map sidesteps an unrelated known issue where an
  # empty map round-trips through the "headers,omitempty" JSON tag as null
  # and produces a perpetual diff on refresh (see final test report).
  headers = {
    "X-Check" = "1"
  }
}

resource "axonops_healthcheck_tcp" "t" {
  cluster_name = "ccluster"
  cluster_type = "cassandra"
  name         = "tcp-check"
  tcp          = "0.0.0.0:9042"
}

resource "axonops_healthcheck_shell" "s" {
  cluster_name = "ccluster"
  cluster_type = "cassandra"
  name         = "shell-check"
  script       = "/usr/bin/true"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("axonops_healthcheck_http.h", "id"),
					resource.TestCheckResourceAttrSet("axonops_healthcheck_tcp.t", "id"),
					resource.TestCheckResourceAttrSet("axonops_healthcheck_shell.s", "id"),
					testAccCheckHealthchecksDocumentHasAll(srv, "cassandra", "ccluster", "http-check", "tcp-check", "shell-check"),
				),
			},
		},
	})
}

// testAccCheckHealthchecksDocumentHasAll inspects the mock server's document
// directly (bypassing Terraform state) to confirm all three healthchecks
// really persisted server-side, catching a lost-update race even if
// Terraform's own state happens to look consistent.
func testAccCheckHealthchecksDocumentHasAll(srv *mockAxonOpsServer, clusterType, clusterName string, httpName, tcpName, shellName string) resource.TestCheckFunc {
	return func(_ *terraform.State) error {
		srv.mu.Lock()
		defer srv.mu.Unlock()

		doc := srv.healthchecks[clusterKey(clusterType, clusterName)]
		if doc == nil {
			return fmt.Errorf("no healthchecks document found for %s/%s", clusterType, clusterName)
		}

		hasHTTP := false
		for _, c := range doc.HTTPChecks {
			if c.Name == httpName {
				hasHTTP = true
			}
		}
		hasTCP := false
		for _, c := range doc.TCPChecks {
			if c.Name == tcpName {
				hasTCP = true
			}
		}
		hasShell := false
		for _, c := range doc.ShellChecks {
			if c.Name == shellName {
				hasShell = true
			}
		}

		if !hasHTTP || !hasTCP || !hasShell {
			return fmt.Errorf("healthchecks document missing entries: http=%v tcp=%v shell=%v (document: %+v)", hasHTTP, hasTCP, hasShell, doc)
		}
		return nil
	}
}

// TestAccHealthcheckHTTP_serverShape covers the fields the server actually
// stores: the URL under "http", headers as lists and tls_skip_verify. body and
// expected_status are dropped by the server and must not cause a diff.
func TestAccHealthcheckHTTP_serverShape(t *testing.T) {
	srv := newAccTestServer(t)

	config := func(url, accept string, skip bool) string {
		return testAccProviderConfig(srv.URL()) + fmt.Sprintf(`
resource "axonops_healthcheck_http" "h" {
  cluster_name    = "ccluster"
  name            = "http-shape"
  url             = %q
  method          = "POST"
  body            = "{\"check\":\"deep\"}"
  expected_status = 204
  tls_skip_verify = %t
  headers = {
    "Accept" = %q
  }
}

data "axonops_healthcheck_http" "h" {
  cluster_name = "ccluster"
  name         = axonops_healthcheck_http.h.name
}
`, url, skip, accept)
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config("https://localhost:8443/health", "application/json", true),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("axonops_healthcheck_http.h", "url", "https://localhost:8443/health"),
					resource.TestCheckResourceAttr("axonops_healthcheck_http.h", "headers.Accept", "application/json"),
					resource.TestCheckResourceAttr("axonops_healthcheck_http.h", "tls_skip_verify", "true"),
					resource.TestCheckResourceAttr("axonops_healthcheck_http.h", "body", `{"check":"deep"}`),
					resource.TestCheckResourceAttr("axonops_healthcheck_http.h", "expected_status", "204"),
					resource.TestCheckResourceAttr("data.axonops_healthcheck_http.h", "url", "https://localhost:8443/health"),
					resource.TestCheckResourceAttr("data.axonops_healthcheck_http.h", "headers.Accept", "application/json"),
					resource.TestCheckResourceAttr("data.axonops_healthcheck_http.h", "tls_skip_verify", "true"),
					testAccCheckHTTPHealthcheckURL(srv, "ccluster", "http-shape", "https://localhost:8443/health"),
				),
			},
			{
				Config: config("http://localhost:8080/health", "text/plain", false),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("axonops_healthcheck_http.h", "headers.Accept", "text/plain"),
					resource.TestCheckResourceAttr("axonops_healthcheck_http.h", "tls_skip_verify", "false"),
					testAccCheckHTTPHealthcheckURL(srv, "ccluster", "http-shape", "http://localhost:8080/health"),
				),
			},
			{
				ResourceName:      "axonops_healthcheck_http.h",
				ImportState:       true,
				ImportStateId:     "cassandra/ccluster/http-shape",
				ImportStateVerify: true,
				// Not stored by the server, so import cannot recover them.
				ImportStateVerifyIgnore: []string{"body", "expected_status"},
			},
		},
	})
}

func testAccCheckHTTPHealthcheckURL(srv *mockAxonOpsServer, clusterName, name, want string) resource.TestCheckFunc {
	return func(_ *terraform.State) error {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		doc := srv.healthchecks[clusterKey("cassandra", clusterName)]
		if doc == nil {
			return fmt.Errorf("no healthchecks document for %s", clusterName)
		}
		for _, c := range doc.HTTPChecks {
			if c.Name == name {
				if c.URL != want {
					return fmt.Errorf("server URL = %q, want %q", c.URL, want)
				}
				return nil
			}
		}
		return fmt.Errorf("HTTP healthcheck %q not on server", name)
	}
}
