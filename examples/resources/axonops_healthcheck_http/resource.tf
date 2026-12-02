variable "app_health_token" {
  type      = string
  sensitive = true
}

# Check Schema Registry health endpoint
resource "axonops_healthcheck_http" "schema_registry_health" {
  cluster_name          = "my-kafka-cluster"
  name                  = "Schema Registry Health"
  url                   = "http://localhost:8081/subjects"
  method                = "GET"
  interval              = "1m"
  timeout               = "30s"
  supported_agent_types = ["schema-registry"]
}

# Check Kafka Connect health endpoint
resource "axonops_healthcheck_http" "connect_health" {
  cluster_name          = "my-kafka-cluster"
  name                  = "Kafka Connect Health"
  url                   = "http://localhost:8083/connectors"
  method                = "GET"
  interval              = "1m"
  timeout               = "30s"
  supported_agent_types = ["all"]
}

# Check custom application health with headers
resource "axonops_healthcheck_http" "app_health" {
  cluster_name = "my-kafka-cluster"
  name         = "Application Health"
  url          = "http://localhost:8080/health"
  method       = "GET"
  interval     = "30s"
  timeout      = "10s"
  headers = {
    "Accept"        = "application/json"
    "Authorization" = "Bearer ${var.app_health_token}"
  }
  supported_agent_types = ["all"]
}

# HTTPS endpoint with a self-signed certificate. Skip verification only on
# trusted networks: the agent accepts any certificate.
resource "axonops_healthcheck_http" "https_self_signed" {
  cluster_name          = "my-kafka-cluster"
  name                  = "Internal HTTPS Health"
  url                   = "https://localhost:8443/health"
  tls_skip_verify       = true
  interval              = "1m"
  timeout               = "15s"
  supported_agent_types = ["all"]
}
