# Restart Cassandra with systemd and wait for the CQL port to come back.
# The wait loop is unbounded: a node that never comes up runs until script_execution_timeout.
# In a heredoc, write shell ${VAR} as $${VAR}; {{...}} placeholders need no escaping.
resource "axonops_cassandra_rolling_restart_settings" "example" {
  cluster_name = "my-cassandra-cluster"

  restart_script = <<-EOT
    set -e
    sudo systemctl restart cassandra
    until ss -ltn | grep -q '{{.comp_listen_address}}:{{.comp_native_transport_port}}'; do
      sleep 3
    done
  EOT

  script_execution_timeout = "15m"
  dc_parallelism           = 1
  rack_parallelism         = 1
  node_parallelism         = 1
}

# Keep the script in its own file (restart-dse.sh must exist next to the configuration)
resource "axonops_cassandra_rolling_restart_settings" "dse" {
  cluster_name   = "my-dse-cluster"
  cluster_type   = "dse"
  restart_script = file("${path.module}/restart-dse.sh")
}
