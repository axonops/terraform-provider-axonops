package main

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const testAccRollingRestartName = "axonops_cassandra_rolling_restart_settings.t"

func testAccRollingRestartIs(srv *mockAxonOpsServer, clusterType string, want mockRollingRestartSettings) resource.TestCheckFunc {
	return func(*terraform.State) error {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		got := srv.rollingRestart[clusterKey(clusterType, "ccluster")]
		if got == nil || *got != want {
			return fmt.Errorf("expected server rolling restart settings %+v, got %+v", want, got)
		}
		return nil
	}
}

func testAccRollingRestartConfig(srv *mockAxonOpsServer, attrs string) string {
	return testAccProviderConfig(srv.URL()) + `
resource "axonops_cassandra_rolling_restart_settings" "t" {
  cluster_name = "ccluster"
` + attrs + `
}
`
}

func TestAccCassandraRollingRestartSettings_crud(t *testing.T) {
	srv := newAccTestServer(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccRollingRestartIs(srv, "cassandra", *mockDefaultRollingRestart("cassandra")),
		Steps: []resource.TestStep{
			{
				Config: testAccRollingRestartConfig(srv, `
  restart_script = "sudo systemctl restart cassandra"
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(testAccRollingRestartName, "cluster_type", "cassandra"),
					resource.TestCheckResourceAttr(testAccRollingRestartName, "script_execution_timeout", "5m"),
					resource.TestCheckResourceAttr(testAccRollingRestartName, "dc_parallelism", "1"),
					resource.TestCheckResourceAttr(testAccRollingRestartName, "rack_parallelism", "1"),
					resource.TestCheckResourceAttr(testAccRollingRestartName, "node_parallelism", "1"),
					testAccRollingRestartIs(srv, "cassandra", mockRollingRestartSettings{
						RestartScript:          "sudo systemctl restart cassandra",
						ScriptExecutionTimeout: "5m",
						DCParallelism:          1,
						RackParallelism:        1,
						NodeParallelism:        1,
					}),
				),
			},
			{
				// Newlines, quotes and {{...}} placeholders reach the server unchanged.
				Config: testAccRollingRestartConfig(srv, `
  restart_script           = <<-EOT
    echo 'restarting';
    ss -l | grep "{{.comp_listen_address}}:{{.comp_native_transport_port}}" && echo <up>
  EOT
  script_execution_timeout = "15m"
  dc_parallelism           = 2
  rack_parallelism         = 3
  node_parallelism         = 4
`),
				Check: testAccRollingRestartIs(srv, "cassandra", mockRollingRestartSettings{
					RestartScript:          "echo 'restarting';\nss -l | grep \"{{.comp_listen_address}}:{{.comp_native_transport_port}}\" && echo <up>\n",
					ScriptExecutionTimeout: "15m",
					DCParallelism:          2,
					RackParallelism:        3,
					NodeParallelism:        4,
				}),
			},
			{
				ResourceName:                         testAccRollingRestartName,
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "cluster_name",
				ImportStateId:                        "cassandra/ccluster",
			},
		},
	})
}

// TestAccCassandraRollingRestartSettings_dseDestroy checks that destroying the
// settings of a DSE cluster restores the DSE script, not the Cassandra one.
func TestAccCassandraRollingRestartSettings_dseDestroy(t *testing.T) {
	srv := newAccTestServer(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccRollingRestartIs(srv, "dse", *mockDefaultRollingRestart("dse")),
		Steps: []resource.TestStep{
			{Config: testAccRollingRestartConfig(srv, `
  cluster_type   = "dse"
  restart_script = "sudo systemctl restart dse"
`)},
		},
	})
}

// TestAccCassandraRollingRestartSettings_drift checks that a change made
// outside Terraform is detected and reverted.
func TestAccCassandraRollingRestartSettings_drift(t *testing.T) {
	srv := newAccTestServer(t)
	config := testAccRollingRestartConfig(srv, `
  restart_script = "sudo systemctl restart cassandra"
`)
	want := *mockDefaultRollingRestart("cassandra")
	want.RestartScript = "sudo systemctl restart cassandra"

	for name, mutate := range map[string]func(*mockRollingRestartSettings){
		"script":  func(s *mockRollingRestartSettings) { s.RestartScript = "true" },
		"timeout": func(s *mockRollingRestartSettings) { s.ScriptExecutionTimeout = "9m" },
		"dc":      func(s *mockRollingRestartSettings) { s.DCParallelism = 7 },
		"rack":    func(s *mockRollingRestartSettings) { s.RackParallelism = 7 },
		"node":    func(s *mockRollingRestartSettings) { s.NodeParallelism = 7 },
	} {
		t.Run(name, func(t *testing.T) {
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{Config: config},
					{
						PreConfig: func() {
							srv.mu.Lock()
							defer srv.mu.Unlock()
							mutate(srv.rollingRestart[clusterKey("cassandra", "ccluster")])
						},
						Config:             config,
						PlanOnly:           true,
						ExpectNonEmptyPlan: true,
					},
					{Config: config, Check: testAccRollingRestartIs(srv, "cassandra", want)},
				},
			})
		})
	}
}

// TestAccCassandraRollingRestartSettings_equivalentTimeout checks that the same
// timeout spelled differently on the server is not reported as drift.
func TestAccCassandraRollingRestartSettings_equivalentTimeout(t *testing.T) {
	srv := newAccTestServer(t)
	config := testAccRollingRestartConfig(srv, `
  restart_script           = "sudo systemctl restart cassandra"
  script_execution_timeout = "60m"
`)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					srv.mu.Lock()
					defer srv.mu.Unlock()
					srv.rollingRestart[clusterKey("cassandra", "ccluster")].ScriptExecutionTimeout = "1h"
				},
				Config:   config,
				PlanOnly: true,
			},
		},
	})
}

func TestAccCassandraRollingRestartSettings_invalidInputs(t *testing.T) {
	srv := newAccTestServer(t)
	const script = `restart_script = "true"` + "\n"

	cases := []struct {
		name  string
		attrs string
		err   string
	}{
		{"missing script", ``, `restart_script`},
		{"empty script", `restart_script = ""`, `must not be blank`},
		{"blank script", `restart_script = " \n "`, `must not be blank`},
		{"compound timeout", script + `script_execution_timeout = "1h30m"`, `single-unit duration`},
		{"timeout without unit", script + `script_execution_timeout = "60"`, `single-unit duration`},
		{"zero timeout", script + `script_execution_timeout = "0s"`, `single-unit duration`},
		{"sub-second timeout", script + `script_execution_timeout = "500ms"`, `single-unit duration`},
		{"zero dc_parallelism", script + `dc_parallelism = 0`, `between 1 and 32767`},
		{"negative rack_parallelism", script + `rack_parallelism = -1`, `between 1 and 32767`},
		{"node_parallelism overflow", script + `node_parallelism = 32768`, `between 1 and 32767`},
		{"kafka cluster_type", script + `cluster_type = "kafka"`, `value must be one of`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config:      testAccRollingRestartConfig(srv, tc.attrs),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(tc.err),
				}},
			})
		})
	}
}

func TestAccCassandraRollingRestartSettings_invalidImportID(t *testing.T) {
	srv := newAccTestServer(t)
	config := testAccRollingRestartConfig(srv, `
  restart_script = "true"
`)

	cases := []struct {
		id  string
		err string
	}{
		{"ccluster", `cluster_type/cluster_name`},
		{"cassandra/", `cluster_type/cluster_name`},
		{"kafka/ccluster", `cassandra or dse`},
	}

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config:        config,
					ResourceName:  testAccRollingRestartName,
					ImportState:   true,
					ImportStateId: tc.id,
					ExpectError:   regexp.MustCompile(tc.err),
				}},
			})
		})
	}
}

// TestAccCassandraRollingRestartSettings_respelledTimeout checks that a write
// is confirmed when the server stores the timeout in another spelling.
func TestAccCassandraRollingRestartSettings_respelledTimeout(t *testing.T) {
	srv := newAccTestServer(t)
	srv.rollingRestartRespell = map[string]string{"60m": "1h"}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: testAccRollingRestartConfig(srv, `
  restart_script           = "true"
  script_execution_timeout = "60m"
`),
			Check: resource.TestCheckResourceAttr(testAccRollingRestartName, "script_execution_timeout", "60m"),
		}},
	})
}

// TestAccCassandraRollingRestartSettings_serverErrors checks that a failed
// request in each operation is reported and that a retry recovers.
func TestAccCassandraRollingRestartSettings_serverErrors(t *testing.T) {
	srv := newAccTestServer(t)
	failPut := func() {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		srv.rollingRestartFailPuts = 1
	}
	failGet := func() {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		srv.rollingRestartFailGets = 1
	}
	initial := testAccRollingRestartConfig(srv, `
  restart_script = "true"
`)
	changed := testAccRollingRestartConfig(srv, `
  restart_script = "sudo systemctl restart cassandra"
`)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccRollingRestartIs(srv, "cassandra", *mockDefaultRollingRestart("cassandra")),
		Steps: []resource.TestStep{
			{PreConfig: failPut, Config: initial, ExpectError: regexp.MustCompile(`Unable to set rolling restart settings`)},
			{Config: initial},
			{PreConfig: failGet, Config: initial, ExpectError: regexp.MustCompile(`Unable to read rolling restart settings`)},
			{PreConfig: failPut, Config: changed, ExpectError: regexp.MustCompile(`Unable to update rolling restart settings`)},
			{Config: changed, Check: resource.TestCheckResourceAttr(testAccRollingRestartName, "restart_script", "sudo systemctl restart cassandra")},
			{PreConfig: failPut, Config: changed, Destroy: true, ExpectError: regexp.MustCompile(`Unable to reset rolling restart settings`)},
		},
	})
}

// TestAccCassandraRollingRestartSettings_replace checks that changing the
// cluster resets the old one and recreates the settings on the new one.
func TestAccCassandraRollingRestartSettings_replace(t *testing.T) {
	config := func(srv *mockAxonOpsServer, clusterType, clusterName string) string {
		return testAccProviderConfig(srv.URL()) + fmt.Sprintf(`
resource "axonops_cassandra_rolling_restart_settings" "t" {
  cluster_name   = %q
  cluster_type   = %q
  restart_script = "true"
}
`, clusterName, clusterType)
	}

	for name, to := range map[string][2]string{
		"cluster_name": {"cassandra", "other"},
		"cluster_type": {"dse", "ccluster"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newAccTestServer(t)
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{Config: config(srv, "cassandra", "ccluster")},
					{
						Config: config(srv, to[0], to[1]),
						ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
							plancheck.ExpectResourceAction(testAccRollingRestartName, plancheck.ResourceActionReplace),
						}},
						Check: testAccRollingRestartIs(srv, "cassandra", *mockDefaultRollingRestart("cassandra")),
					},
				},
			})
		})
	}
}
