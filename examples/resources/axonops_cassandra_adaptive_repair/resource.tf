# Basic adaptive repair — segment concurrency auto-calculated from cluster topology
resource "axonops_cassandra_adaptive_repair" "basic" {
  cluster_name = "my-cassandra-cluster"
  active       = true
}

# Custom configuration with explicit segment concurrency limit
resource "axonops_cassandra_adaptive_repair" "custom" {
  cluster_name            = "my-cassandra-cluster"
  active                  = true
  max_concurrent_segments = 20
  gc_grace_threshold      = 43200 # 12 hours
  segment_retries         = 5
}

# Faster repairs: run ahead of schedule to utilise spare capacity
resource "axonops_cassandra_adaptive_repair" "fast" {
  cluster_name             = "my-cassandra-cluster"
  active                   = true
  repair_ahead_of_schedule = true
}

# With table exclusions
resource "axonops_cassandra_adaptive_repair" "with_exclusions" {
  cluster_name       = "my-cassandra-cluster"
  active             = true
  filter_twcs_tables = true
  blacklisted_tables = [
    "my_keyspace.large_table",
    "analytics.raw_events",
  ]
}
