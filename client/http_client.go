package axonopsClient

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const axonops_api_version = "api/v1"

// esc escapes a single URL path segment so user-supplied names containing
// "/", "?", "#" or spaces cannot alter the request path.
func esc(s string) string {
	return url.PathEscape(s)
}

const redacted = "***REDACTED***"

// sensitiveKeyParts marks JSON keys whose values may hold credentials:
// integration params (webhook URLs, API keys, passwords), connector configs
// and backup remote configs.
var sensitiveKeyParts = []string{"password", "secret", "token", "key", "config", "params", "url", "credential", "header", "authorization"}

// sensitiveKeys are matched exactly because they are too short to match as
// substrings: "http" holds the healthcheck URL but is also part of "httpchecks".
var sensitiveKeys = map[string]bool{"http": true}

// redactBody returns body with values of sensitive JSON keys replaced, so
// AXONOPS_DEBUG output never contains secrets. Non-JSON bodies are replaced
// entirely.
func redactBody(body []byte) string {
	var v interface{}
	if err := json.Unmarshal(body, &v); err != nil {
		return fmt.Sprintf("<%d bytes, non-JSON body not shown>", len(body))
	}
	out, err := json.Marshal(redactValue(v))
	if err != nil {
		return fmt.Sprintf("<%d bytes, body not shown>", len(body))
	}
	return string(out)
}

func redactValue(v interface{}) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		for k, val := range t {
			if isSensitiveKey(k) {
				t[k] = redacted
			} else {
				t[k] = redactValue(val)
			}
		}
		return t
	case []interface{}:
		for i := range t {
			t[i] = redactValue(t[i])
		}
		return t
	default:
		return v
	}
}

func isSensitiveKey(k string) bool {
	lk := strings.ToLower(k)
	if sensitiveKeys[lk] {
		return true
	}
	for _, part := range sensitiveKeyParts {
		if strings.Contains(lk, part) {
			return true
		}
	}
	return false
}

// debugRequest logs request details for debugging
func debugRequest(req *http.Request, body []byte) {
	if os.Getenv("AXONOPS_DEBUG") == "" {
		return
	}
	fmt.Printf("[AXONOPS DEBUG] === REQUEST ===\n")
	fmt.Printf("[AXONOPS DEBUG] Method: %s\n", req.Method)
	fmt.Printf("[AXONOPS DEBUG] URL: %s\n", req.URL.String())
	fmt.Printf("[AXONOPS DEBUG] Headers:\n")
	for key, values := range req.Header {
		for _, value := range values {
			// Never print credentials, not even partially.
			if key == "Authorization" {
				fmt.Printf("[AXONOPS DEBUG]   %s: %s\n", key, redacted)
			} else {
				fmt.Printf("[AXONOPS DEBUG]   %s: %s\n", key, value)
			}
		}
	}
	if len(body) > 0 {
		fmt.Printf("[AXONOPS DEBUG] Body: %s\n", redactBody(body))
	}
}

// debugResponse logs response details for debugging
func debugResponse(resp *http.Response, body []byte) {
	if os.Getenv("AXONOPS_DEBUG") == "" {
		return
	}
	fmt.Printf("[AXONOPS DEBUG] === RESPONSE ===\n")
	fmt.Printf("[AXONOPS DEBUG] Status: %d %s\n", resp.StatusCode, resp.Status)
	fmt.Printf("[AXONOPS DEBUG] Headers:\n")
	for key, values := range resp.Header {
		for _, value := range values {
			fmt.Printf("[AXONOPS DEBUG]   %s: %s\n", key, value)
		}
	}
	if len(body) > 0 {
		// Truncate long responses
		bodyStr := redactBody(body)
		if len(bodyStr) > 500 {
			fmt.Printf("[AXONOPS DEBUG] Body (truncated): %s...\n", bodyStr[:500])
		} else {
			fmt.Printf("[AXONOPS DEBUG] Body: %s\n", bodyStr)
		}
	}
}

type AxonopsHttpClient struct {
	client      *http.Client
	protocol    string
	axonopsHost string
	apiKey      string
	orgid       string
	tokenType   string
}

func (c *AxonopsHttpClient) OrgId() string {
	return c.orgid
}

func CreateHTTPClient(protocol, axonopsHost, apiKey, orgid, tokenType string, tlsSkipVerify bool) *AxonopsHttpClient {

	return &AxonopsHttpClient{
		protocol:    protocol,
		axonopsHost: axonopsHost,
		apiKey:      apiKey,
		client: &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: tlsSkipVerify}, // #nosec G402 -- opt-in via tls_skip_verify; the provider emits a warning diagnostic
			},
		},
		orgid:     orgid,
		tokenType: tokenType,
	}
}

// {
// 	"configs": [
// 	  {
// 		"name": "string",
// 		"value": "string"
// 	  }
// 	],
// 	"partitionCount": 0,
// 	"replicationFactor": 0,
// 	"topicName": "string"
// }

type KafkaTopic struct {
	TopicName         string             `json:"topicName"`
	PartitionCount    int32              `json:"partitionCount"`
	ReplicationFactor int32              `json:"replicationFactor"`
	Configs           []KafkaTopicConfig `json:"configs"`
}

type KafkaTopicConfig struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (c *AxonopsHttpClient) CreateTopic(ctx context.Context, topicName, clusterName string, partitionCount, replicationFactor int32, topicConfigs []KafkaTopicConfig) error {

	payload := KafkaTopic{
		TopicName:         topicName,
		PartitionCount:    partitionCount,
		ReplicationFactor: replicationFactor,
		Configs:           topicConfigs,
	}

	payloadJson, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/topics", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return fmt.Errorf("failed to create POST request for url %v: %w", url, err)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJson)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send POST request: %w", err)
	}

	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 201 {
		return nil
	} else {
		return fmt.Errorf("failed to send POST request: status %d for url %v with topicName:%v, body: %s", resp.StatusCode, url, topicName, string(bodyBytes))
	}

}

// TopicInfo represents topic information returned from the API
type TopicInfo struct {
	Name              string             `json:"name"`
	IsInternal        bool               `json:"isInternal"`
	Partitions        int32              `json:"partitionCount"`
	ReplicationFactor int32              `json:"replicationFactor"`
	Config            []KafkaTopicConfig `json:"-"` // Populated from configs endpoint
}

// TopicConfigEntry represents a config entry from the configs endpoint
type TopicConfigEntry struct {
	Name            string `json:"name"`
	Value           string `json:"value"`
	Source          string `json:"source"`
	IsExplicitlySet bool   `json:"isExplicitlySet"`
}

// TopicConfigDescription wraps config entries for a topic
type TopicConfigDescription struct {
	TopicName     string             `json:"topicName"`
	ConfigEntries []TopicConfigEntry `json:"configEntries"`
}

// TopicConfigResponse is the response from the configs endpoint
type TopicConfigResponse struct {
	TopicDescription []TopicConfigDescription `json:"topicDescription"`
}

// GetTopic retrieves a topic's information including configs
func (c *AxonopsHttpClient) GetTopic(ctx context.Context, topicName, clusterName string) (*TopicInfo, error) {
	// Get basic topic info
	topicUrl := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/topics/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(topicName))

	req, err := http.NewRequestWithContext(ctx, "GET", topicUrl, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, topicUrl)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 404 {
		return nil, nil
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("failed to get topic: status %d for url %v, body: %s", resp.StatusCode, topicUrl, string(bodyBytes))
	}

	var topicInfo TopicInfo
	if err := json.Unmarshal(bodyBytes, &topicInfo); err != nil {
		return nil, fmt.Errorf("failed to decode topic response: %w", err)
	}

	// Get topic configs
	configUrl := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/topics/%s/configs", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(topicName))

	configReq, err := http.NewRequestWithContext(ctx, "GET", configUrl, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request for configs: %w", err)
	}

	if c.apiKey != "" {
		configReq.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	configResp, err := c.client.Do(configReq)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request for configs: %w", err)
	}
	defer configResp.Body.Close() //nolint:errcheck

	if configResp.StatusCode == 200 {
		var configResponse TopicConfigResponse
		if err := json.NewDecoder(configResp.Body).Decode(&configResponse); err != nil {
			return nil, fmt.Errorf("failed to decode configs response: %w", err)
		}

		// Only include explicitly set configs
		if len(configResponse.TopicDescription) > 0 {
			for _, entry := range configResponse.TopicDescription[0].ConfigEntries {
				if entry.IsExplicitlySet {
					topicInfo.Config = append(topicInfo.Config, KafkaTopicConfig{
						Name:  entry.Name,
						Value: entry.Value,
					})
				}
			}
		}
	}

	return &topicInfo, nil
}

// GetTopics retrieves all topics for a cluster
func (c *AxonopsHttpClient) GetTopics(ctx context.Context, clusterName string) ([]TopicInfo, error) {
	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/topics", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, url)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("failed to get topics: status %d for url %v", resp.StatusCode, url)
	}

	var topics []TopicInfo
	if err := json.NewDecoder(resp.Body).Decode(&topics); err != nil {
		return nil, fmt.Errorf("failed to decode topics response: %w", err)
	}

	return topics, nil
}

func (c *AxonopsHttpClient) DeleteTopic(ctx context.Context, topicName, clusterName string) error {

	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/topics/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(topicName))

	req, err := http.NewRequestWithContext(ctx, "DELETE", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create DELETE request for url %v: %w", url, err)
	}

	// Set headers
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.doDeleteWithRetry(req, nil)
	if err != nil {
		return fmt.Errorf("failed to send DELETE request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if isDeleteSuccess(resp.StatusCode) {
		return nil
	}
	return fmt.Errorf("failed to send DELETE request: status %d for url %v with topicName:%v", resp.StatusCode, url, topicName)
}

type ConfigsWrapper struct {
	Configs []KafkaUpdateTopicConfig `json:"configs"`
}

type KafkaUpdateTopicConfig struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Op    string `json:"op"`
}

func (c *AxonopsHttpClient) UpdateTopicConfig(ctx context.Context, topicName, clusterName string, partitionCount, replicationFactor int32, topicConfigs []KafkaUpdateTopicConfig) error {

	payload := ConfigsWrapper{
		Configs: topicConfigs,
	}

	payloadJson, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/topics/%s/configs", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(topicName))

	req, err := http.NewRequestWithContext(ctx, "PUT", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return fmt.Errorf("failed to create PUT request for url %v: %w", url, err)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send PUT request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode == 204 {
		return nil
	} else {
		return fmt.Errorf("failed to send PUT request: status %d for url %v with topicName:%v and payload %+v", resp.StatusCode, url, topicName, payload)
	}
}

// doJSON sends a request with an optional JSON body and returns the status
// code and response body.
func (c *AxonopsHttpClient) doJSON(ctx context.Context, method, reqURL string, payload interface{}) (int, []byte, error) {
	var body io.Reader
	var payloadJson []byte
	if payload != nil {
		var err error
		payloadJson, err = json.Marshal(payload)
		if err != nil {
			return 0, nil, fmt.Errorf("failed to encode JSON payload: %w", err)
		}
		body = bytes.NewReader(payloadJson)
	}

	req, err := http.NewRequestWithContext(ctx, method, reqURL, body)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to create %s request for url %v: %w", method, reqURL, err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJson)

	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to send %s request: %w", method, err)
	}
	defer resp.Body.Close() //nolint:errcheck

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, respBody)

	return resp.StatusCode, respBody, nil
}

// SetTopicPartitions increases the partition count of a topic.
func (c *AxonopsHttpClient) SetTopicPartitions(ctx context.Context, topicName, clusterName string, partitions int32) error {
	reqURL := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/topics/%s/partitions", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(topicName))
	status, body, err := c.doJSON(ctx, "PUT", reqURL, map[string]int32{"partitions": partitions})
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return fmt.Errorf("failed to set partitions: status %d for url %v, body: %s", status, reqURL, string(body))
	}
	return nil
}

// SetTopicReplicationFactor changes the replication factor of a topic.
func (c *AxonopsHttpClient) SetTopicReplicationFactor(ctx context.Context, topicName, clusterName string, replicationFactor int32) error {
	reqURL := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/topics/%s/replicationfactor", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(topicName))
	payload := map[string]string{"replication_factor": fmt.Sprintf("%d", replicationFactor)}
	status, body, err := c.doJSON(ctx, "PUT", reqURL, payload)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return fmt.Errorf("failed to set replication factor: status %d for url %v, body: %s", status, reqURL, string(body))
	}
	return nil
}

// ACL types and methods

type KafkaACL struct {
	ResourceType        string `json:"resourceType"`
	ResourceName        string `json:"resourceName"`
	ResourcePatternType string `json:"resourcePatternType"`
	Principal           string `json:"principal"`
	Host                string `json:"host"`
	Operation           string `json:"operation"`
	PermissionType      string `json:"permissionType"`
}

type ACLResource struct {
	ResourceType        string     `json:"resourceType"`
	ResourceName        string     `json:"resourceName"`
	ResourcePatternType string     `json:"resourcePatternType"`
	ACLs                []KafkaACL `json:"acls"`
}

type ACLResponse struct {
	ACLResources []ACLResource `json:"aclResources"`
}

func (c *AxonopsHttpClient) GetACLs(ctx context.Context, clusterName string) (*ACLResponse, error) {
	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/acls", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, url)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, body)

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("failed to get ACLs: status %d, body: %s", resp.StatusCode, string(body))
	}

	var result ACLResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to decode ACL response: %w", err)
	}

	return &result, nil
}

func (c *AxonopsHttpClient) CreateACL(ctx context.Context, clusterName string, acl KafkaACL) error {
	payloadJson, err := json.Marshal(acl)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/acls", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return fmt.Errorf("failed to create POST request for url %v: %w", url, err)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send POST request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode == 200 || resp.StatusCode == 204 {
		return nil
	} else {
		return fmt.Errorf("failed to create ACL: status %d for url %v with acl:%+v", resp.StatusCode, url, acl)
	}
}

func (c *AxonopsHttpClient) DeleteACL(ctx context.Context, clusterName string, acl KafkaACL) error {
	payloadJson, err := json.Marshal(acl)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/acls", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "DELETE", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return fmt.Errorf("failed to create DELETE request for url %v: %w", url, err)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.doDeleteWithRetry(req, payloadJson)
	if err != nil {
		return fmt.Errorf("failed to send DELETE request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if isDeleteSuccess(resp.StatusCode) {
		return nil
	}
	return fmt.Errorf("failed to delete ACL: status %d for url %v with acl:%+v", resp.StatusCode, url, acl)
}

// Kafka Connect Connector types and methods

type KafkaConnector struct {
	Name   string            `json:"name"`
	Config map[string]string `json:"config"`
}

type KafkaConnectorConfig struct {
	Config map[string]string `json:"config"`
}

type KafkaConnectorResponse struct {
	Name   string            `json:"name"`
	Config map[string]string `json:"config"`
	Tasks  []ConnectorTask   `json:"tasks"`
	Type   string            `json:"type"`
}

type ConnectorTask struct {
	Connector string `json:"connector"`
	Task      int    `json:"task"`
}

// ConnectorsListResponse represents the response from the connectors list endpoint
type ConnectorsListResponse struct {
	ClusterName    string                        `json:"clusterName"`
	ClusterAddress string                        `json:"clusterAddress"`
	Connectors     map[string]ConnectorListEntry `json:"connectors"`
}

type ConnectorListEntry struct {
	Info   KafkaConnectorResponse `json:"info"`
	Status ConnectorStatus        `json:"status"`
}

type ConnectorStatus struct {
	Name      string                `json:"name"`
	Connector ConnectorStateInfo    `json:"connector"`
	Tasks     []ConnectorTaskStatus `json:"tasks"`
	Type      string                `json:"type"`
}

type ConnectorStateInfo struct {
	State    string `json:"state"`
	WorkerId string `json:"worker_id"`
}

type ConnectorTaskStatus struct {
	Id       int    `json:"id"`
	State    string `json:"state"`
	WorkerId string `json:"worker_id"`
	Trace    string `json:"trace"`
}

func (c *AxonopsHttpClient) CreateConnector(ctx context.Context, clusterName, connectClusterName string, connector KafkaConnector) (*KafkaConnectorResponse, error) {
	payloadJson, err := json.Marshal(connector)
	if err != nil {
		return nil, fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/connect/%s/connector", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(connectClusterName))

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return nil, fmt.Errorf("failed to create POST request: %w for url %v", err, url)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJson)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send POST request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 200 || resp.StatusCode == 201 {
		var result KafkaConnectorResponse
		if err := json.Unmarshal(bodyBytes, &result); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}
		return &result, nil
	} else {
		return nil, fmt.Errorf("failed to create connector %q: status %d for url %v, body: %s", connector.Name, resp.StatusCode, url, string(bodyBytes))
	}
}

func (c *AxonopsHttpClient) GetConnector(ctx context.Context, clusterName, connectClusterName, connectorName string) (*KafkaConnectorResponse, error) {
	// Use the connectors list endpoint and filter for the specific connector
	// The single connector GET endpoint has known issues with AxonOps API
	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/connect/%s/connectors", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(connectClusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, url)
	}

	// Set headers
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	switch resp.StatusCode {
	case 200:
		var result ConnectorsListResponse
		if err := json.Unmarshal(bodyBytes, &result); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}

		// Find the specific connector in the map
		if connector, exists := result.Connectors[connectorName]; exists {
			return &connector.Info, nil
		}
		return nil, nil // Connector not found
	case 404:
		return nil, nil // Connect cluster or connector not found
	default:
		return nil, fmt.Errorf("failed to get connector: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}
}

func (c *AxonopsHttpClient) UpdateConnectorConfig(ctx context.Context, clusterName, connectClusterName, connectorName string, config map[string]string) (*KafkaConnectorResponse, error) {
	payload := KafkaConnectorConfig{
		Config: config,
	}

	payloadJson, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/connect/%s/%s/config", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(connectClusterName), esc(connectorName))

	req, err := http.NewRequestWithContext(ctx, "PUT", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return nil, fmt.Errorf("failed to create PUT request: %w for url %v", err, url)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJson)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send PUT request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 200 {
		var result KafkaConnectorResponse
		if err := json.Unmarshal(bodyBytes, &result); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}
		return &result, nil
	} else {
		return nil, fmt.Errorf("failed to update connector config: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}
}

func (c *AxonopsHttpClient) DeleteConnector(ctx context.Context, clusterName, connectClusterName, connectorName string) error {
	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/connect/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(connectClusterName), esc(connectorName))

	req, err := http.NewRequestWithContext(ctx, "DELETE", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create DELETE request for url %v: %w", url, err)
	}

	// Set headers
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.doDeleteWithRetry(req, nil)
	if err != nil {
		return fmt.Errorf("failed to send DELETE request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if isDeleteSuccess(resp.StatusCode) {
		return nil
	}
	return fmt.Errorf("failed to delete connector: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
}

// Schema Registry types and methods

type SchemaReference struct {
	Name    string `json:"name"`
	Subject string `json:"subject"`
	Version int    `json:"version"`
}

type CreateSchemaRequest struct {
	Schema     string            `json:"schema"`
	SchemaType string            `json:"schemaType"`
	References []SchemaReference `json:"references,omitempty"`
}

type CreateSchemaResponse struct {
	Id int `json:"id"`
}

type SchemaRegistryVersionedSchema struct {
	Id            int               `json:"id"`
	Version       int               `json:"version"`
	Schema        string            `json:"schema"`
	Type          string            `json:"type"`
	References    []SchemaReference `json:"references"`
	IsSoftDeleted bool              `json:"isSoftDeleted"`
}

func (c *AxonopsHttpClient) CreateSchema(ctx context.Context, clusterName, subject string, schema CreateSchemaRequest) (*CreateSchemaResponse, error) {
	payloadJson, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/registry/subjects/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(subject))

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return nil, fmt.Errorf("failed to create POST request: %w for url %v", err, url)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send POST request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode == 200 || resp.StatusCode == 201 {
		var result CreateSchemaResponse
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}
		return &result, nil
	} else {
		return nil, fmt.Errorf("failed to create schema: status %d for url %v", resp.StatusCode, url)
	}
}

func (c *AxonopsHttpClient) GetSchema(ctx context.Context, clusterName, subject string, version string) (*SchemaRegistryVersionedSchema, error) {
	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/registry/subjects/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(subject), esc(version))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, url)
	}

	// Set headers
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	switch resp.StatusCode {
	case 200:
		var result SchemaRegistryVersionedSchema
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}
		return &result, nil
	case 404:
		return nil, nil // Schema not found
	default:
		return nil, fmt.Errorf("failed to get schema: status %d for url %v", resp.StatusCode, url)
	}
}

func (c *AxonopsHttpClient) DeleteSchema(ctx context.Context, clusterName, subject string) error {
	url := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/registry/subjects/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(subject))

	req, err := http.NewRequestWithContext(ctx, "DELETE", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create DELETE request for url %v: %w", url, err)
	}

	// Set headers
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.doDeleteWithRetry(req, nil)
	if err != nil {
		return fmt.Errorf("failed to send DELETE request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if isDeleteSuccess(resp.StatusCode) {
		return nil
	}
	return fmt.Errorf("failed to delete schema: status %d for url %v", resp.StatusCode, url)
}

// Log Collector types and methods

type LogCollectorConfig struct {
	Name                string   `json:"name"`
	UUID                string   `json:"uuid"`
	Filename            string   `json:"filename"`
	DateFormat          string   `json:"dateFormat"`
	InfoRegex           string   `json:"infoRegex"`
	WarningRegex        string   `json:"warningRegex"`
	ErrorRegex          string   `json:"errorRegex"`
	DebugRegex          string   `json:"debugRegex"`
	SupportedAgentType  []string `json:"supportedAgentType"`
	ErrorAlertThreshold int      `json:"errorAlertThreshold,omitempty"`
	Interval            string   `json:"interval,omitempty"`
	Timeout             string   `json:"timeout,omitempty"`
	Readonly            bool     `json:"readonly,omitempty"`
}

func (c *AxonopsHttpClient) GetLogCollectors(ctx context.Context, clusterType, clusterName string) ([]LogCollectorConfig, error) {
	url := fmt.Sprintf("%s://%s/api/v1/logcollectors/%s/%s/%s", c.protocol, c.axonopsHost, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, url)
	}

	// Set headers
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode == 200 {
		var result []LogCollectorConfig
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}
		return result, nil
	} else {
		return nil, fmt.Errorf("failed to get log collectors: status %d for url %v", resp.StatusCode, url)
	}
}

func (c *AxonopsHttpClient) UpdateLogCollectors(ctx context.Context, clusterType, clusterName string, collectors []LogCollectorConfig) error {
	collectorsJson, err := json.Marshal(collectors)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	reqUrl := fmt.Sprintf("%s://%s/api/v1/logcollectors/%s/%s/%s", c.protocol, c.axonopsHost, esc(c.orgid), esc(clusterType), esc(clusterName))

	// The API expects form-urlencoded data with addlogs parameter
	// URL-encode the JSON to properly handle special characters
	formData := "addlogs=" + url.QueryEscape(string(collectorsJson))

	req, err := http.NewRequestWithContext(ctx, "PUT", reqUrl, bytes.NewBufferString(formData))
	if err != nil {
		return fmt.Errorf("failed to create PUT request: %w for url %v", err, reqUrl)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send PUT request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode == 200 || resp.StatusCode == 204 {
		return nil
	} else {
		return fmt.Errorf("failed to update log collectors: status %d for url %v", resp.StatusCode, reqUrl)
	}
}

// Healthcheck types and methods

type HealthcheckIntegrations struct {
	Type            string   `json:"Type"`
	Routing         []string `json:"Routing"`
	OverrideInfo    bool     `json:"OverrideInfo"`
	OverrideWarning bool     `json:"OverrideWarning"`
	OverrideError   bool     `json:"OverrideError"`
}

type ShellHealthcheck struct {
	ID           string                  `json:"id"`
	Name         string                  `json:"name"`
	Interval     string                  `json:"interval"`
	Timeout      string                  `json:"timeout"`
	Integrations HealthcheckIntegrations `json:"integrations"`
	Readonly     bool                    `json:"readonly"`
	Shell        string                  `json:"shell"`
	Script       string                  `json:"script"`
}

type HTTPHealthcheck struct {
	ID                 string                  `json:"id"`
	Name               string                  `json:"name"`
	Interval           string                  `json:"interval"`
	Timeout            string                  `json:"timeout"`
	Integrations       HealthcheckIntegrations `json:"integrations"`
	Readonly           bool                    `json:"readonly"`
	SupportedAgentType []string                `json:"supportedAgentType"`
	URL                string                  `json:"http"`
	Method             string                  `json:"method"`
	TLSSkipVerify      bool                    `json:"tls_skip_verify"`
	Headers            map[string][]string     `json:"headers,omitempty"`
	Body               string                  `json:"body,omitempty"`
	ExpectedStatus     int                     `json:"expectedStatus,omitempty"`
}

// HeaderLists converts one value per header into the server's
// map[string][]string form. It returns nil for an empty map so the field is
// omitted.
func HeaderLists(h map[string]string) map[string][]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string][]string, len(h))
	for k, v := range h {
		out[k] = []string{v}
	}
	return out
}

// JoinHeaders converts server headers to one value per header, joining
// multiple values with ", ". It never returns nil.
func JoinHeaders(h map[string][]string) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[k] = strings.Join(v, ", ")
	}
	return out
}

type TCPHealthcheck struct {
	ID                 string                  `json:"id"`
	Name               string                  `json:"name"`
	Interval           string                  `json:"interval"`
	Timeout            string                  `json:"timeout"`
	Integrations       HealthcheckIntegrations `json:"integrations"`
	Readonly           bool                    `json:"readonly"`
	SupportedAgentType []string                `json:"supportedAgentType"`
	TCP                string                  `json:"tcp"`
}

type HealthchecksResponse struct {
	ShellChecks []ShellHealthcheck `json:"shellchecks"`
	HTTPChecks  []HTTPHealthcheck  `json:"httpchecks"`
	TCPChecks   []TCPHealthcheck   `json:"tcpchecks"`
}

func (c *AxonopsHttpClient) GetHealthchecks(ctx context.Context, clusterType, clusterName string) (*HealthchecksResponse, error) {
	if clusterType == "" {
		clusterType = "cassandra"
	}
	url := fmt.Sprintf("%s://%s/api/v1/healthchecks/%s/%s/%s", c.protocol, c.axonopsHost, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, url)
	}

	// Set headers
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode == 200 {
		var result HealthchecksResponse
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}
		return &result, nil
	} else {
		return nil, fmt.Errorf("failed to get healthchecks: status %d for url %v", resp.StatusCode, url)
	}
}

func (c *AxonopsHttpClient) UpdateHealthchecks(ctx context.Context, clusterType, clusterName string, healthchecks HealthchecksResponse) error {
	if clusterType == "" {
		clusterType = "cassandra"
	}
	payloadJson, err := json.Marshal(healthchecks)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	reqUrl := fmt.Sprintf("%s://%s/api/v1/healthchecks/%s/%s/%s", c.protocol, c.axonopsHost, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "PUT", reqUrl, bytes.NewBuffer(payloadJson))
	if err != nil {
		return fmt.Errorf("failed to create PUT request: %w for url %v", err, reqUrl)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send PUT request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode == 200 || resp.StatusCode == 204 {
		return nil
	} else {
		return fmt.Errorf("failed to update healthchecks: status %d for url %v", resp.StatusCode, reqUrl)
	}
}

// Adaptive Repair types and methods

type AdaptiveRepairSettings struct {
	Active           bool `json:"Active"`
	GcGraceThreshold int  `json:"GcGraceThreshold"`
	TableParallelism int  `json:"TableParallelism"`
	// MaxConcurrentSegments is the maximum number of adaptive repair segments in flight.
	// -1 means auto-calculated from cluster topology. Replaces TableParallelism.
	MaxConcurrentSegments int      `json:"MaxConcurrentSegments"`
	RepairAheadOfSchedule bool     `json:"RepairAheadOfSchedule"`
	BlacklistedTables     []string `json:"BlacklistedTables"`
	FilterTWCSTables      bool     `json:"FilterTWCSTables"`
	SegmentRetries        int      `json:"SegmentRetries"`
	SegmentsPerVnode      int      `json:"SegmentsPerVnode,omitempty"`
	SegmentTargetSizeMB   int      `json:"SegmentTargetSizeMB,omitempty"`
}

func (c *AxonopsHttpClient) GetCassandraAdaptiveRepair(ctx context.Context, clusterType, clusterName string) (*AdaptiveRepairSettings, error) {
	url := fmt.Sprintf("%s://%s/%s/adaptiveRepair/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, url)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 200 {
		var result AdaptiveRepairSettings
		if err := json.Unmarshal(bodyBytes, &result); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}
		return &result, nil
	} else {
		return nil, fmt.Errorf("failed to get adaptive repair settings: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}
}

func (c *AxonopsHttpClient) UpdateCassandraAdaptiveRepair(ctx context.Context, clusterType, clusterName string, settings AdaptiveRepairSettings) error {
	payloadJson, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/adaptiveRepair/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return fmt.Errorf("failed to create POST request for url %v: %w", url, err)
	}

	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJson)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send POST request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 200 || resp.StatusCode == 204 {
		return nil
	} else {
		return fmt.Errorf("failed to update adaptive repair settings: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}
}

// Cassandra Backup types and methods

type CassandraBackup struct {
	ID                      string   `json:"ID"`
	Tag                     string   `json:"tag"`
	LocalRetentionDuration  string   `json:"LocalRetentionDuration"`
	Remote                  bool     `json:"Remote"`
	RemoteConfig            string   `json:"remoteConfig,omitempty"`
	RemotePath              string   `json:"remotePath,omitempty"`
	RemoteRetentionDuration string   `json:"RemoteRetentionDuration,omitempty"`
	RemoteType              string   `json:"remoteType,omitempty"`
	Timeout                 string   `json:"timeout,omitempty"`
	Transfers               int      `json:"transfers,omitempty"`
	TpsLimit                int      `json:"tpslimit,omitempty"`
	BwLimit                 string   `json:"bwlimit,omitempty"`
	Datacenters             []string `json:"datacenters"`
	Nodes                   []string `json:"nodes"`
	Tables                  []string `json:"tables"`
	Keyspaces               []string `json:"keyspaces"`
	AllTables               bool     `json:"allTables"`
	AllNodes                bool     `json:"allNodes"`
	Schedule                bool     `json:"schedule"`
	ScheduleExpr            string   `json:"scheduleExpr"`
}

type CassandraBackupsResponse struct {
	ScheduledSnapshots []CassandraScheduledSnapshot `json:"ScheduledSnapshots"`
}

type CassandraScheduledSnapshot struct {
	ID     string          `json:"ID"`
	Params json.RawMessage `json:"Params"`
}

type CassandraScheduledParam struct {
	BackupDetails string `json:"BackupDetails"`
}

func (c *AxonopsHttpClient) GetCassandraBackups(ctx context.Context, clusterType, clusterName string) ([]CassandraBackup, error) {
	url := fmt.Sprintf("%s://%s/%s/cassandraScheduleSnapshot/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, url)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("failed to get cassandra backups: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}

	var response CassandraBackupsResponse
	if err := json.Unmarshal(bodyBytes, &response); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	var backups []CassandraBackup
	for _, snapshot := range response.ScheduledSnapshots {
		if len(snapshot.Params) == 0 {
			continue
		}

		// Params can be a JSON string or an array of objects
		var params []CassandraScheduledParam
		if err := json.Unmarshal(snapshot.Params, &params); err != nil {
			// Try as a JSON string containing the array
			var paramsStr string
			if err2 := json.Unmarshal(snapshot.Params, &paramsStr); err2 == nil {
				_ = json.Unmarshal([]byte(paramsStr), &params)
			}
		}

		for _, param := range params {
			if param.BackupDetails != "" {
				var backup CassandraBackup
				if err := json.Unmarshal([]byte(param.BackupDetails), &backup); err != nil {
					continue
				}
				if backup.ID == "" {
					backup.ID = snapshot.ID
				}
				backups = append(backups, backup)
			}
		}
	}

	return backups, nil
}

func (c *AxonopsHttpClient) CreateCassandraBackup(ctx context.Context, clusterType, clusterName string, backup CassandraBackup) error {
	payloadJson, err := json.Marshal(backup)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/cassandraSnapshot/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return fmt.Errorf("failed to create POST request for url %v: %w", url, err)
	}

	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJson)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send POST request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 200 || resp.StatusCode == 201 || resp.StatusCode == 204 {
		return nil
	} else {
		return fmt.Errorf("failed to create cassandra backup: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}
}

func (c *AxonopsHttpClient) DeleteCassandraBackup(ctx context.Context, clusterType, clusterName string, backupIDs []string) error {
	payloadJson, err := json.Marshal(backupIDs)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/cassandraScheduleSnapshot/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "DELETE", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return fmt.Errorf("failed to create DELETE request for url %v: %w", url, err)
	}

	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJson)

	resp, err := c.doDeleteWithRetry(req, payloadJson)
	if err != nil {
		return fmt.Errorf("failed to send DELETE request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if isDeleteSuccess(resp.StatusCode) {
		return nil
	}
	return fmt.Errorf("failed to delete cassandra backup: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
}

// Metric Alert Rule types and methods

type MetricAlertRule struct {
	ID            string                  `json:"id"`
	IsWidget      bool                    `json:"isWidget"`
	Alert         string                  `json:"alert"`
	For           string                  `json:"for"`
	Operator      string                  `json:"operator"`
	WarningValue  float64                 `json:"warningValue"`
	CriticalValue float64                 `json:"criticalValue"`
	Expr          string                  `json:"expr"`
	WidgetTitle   string                  `json:"widgetTitle,omitempty"`
	CorrelationId string                  `json:"correlationId,omitempty"`
	Annotations   MetricAlertAnnotations  `json:"annotations"`
	Filters       []MetricAlertFilter     `json:"filters,omitempty"`
	Integrations  MetricAlertIntegrations `json:"integrations"`
}

type MetricAlertAnnotations struct {
	Description string `json:"description"`
	Summary     string `json:"summary"`
	WidgetUrl   string `json:"widget_url,omitempty"`
}

type MetricAlertFilter struct {
	Name  string   `json:"Name"`
	Value []string `json:"Value"`
}

// flexibleStringSlice unmarshals a JSON array of strings or objects into a
// []string. If the API returns objects instead of strings (as SaaS does), it
// falls back to an empty slice so decoding never fails.
type flexibleStringSlice []string

func (f *flexibleStringSlice) UnmarshalJSON(data []byte) error {
	var ss []string
	if err := json.Unmarshal(data, &ss); err == nil {
		*f = ss
		return nil
	}
	*f = []string{}
	return nil
}

type MetricAlertIntegrations struct {
	Type            string              `json:"Type"`
	Routing         flexibleStringSlice `json:"Routing"`
	OverrideInfo    bool                `json:"OverrideInfo"`
	OverrideWarning bool                `json:"OverrideWarning"`
	OverrideError   bool                `json:"OverrideError"`
}

type AlertRulesResponse struct {
	MetricRules []MetricAlertRule `json:"metricrules"`
}

func (c *AxonopsHttpClient) GetAlertRules(ctx context.Context, clusterType, clusterName string) ([]MetricAlertRule, error) {
	url := fmt.Sprintf("%s://%s/%s/alert-rules/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, url)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("failed to get alert rules: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}

	var response AlertRulesResponse
	if err := json.Unmarshal(bodyBytes, &response); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return response.MetricRules, nil
}

func (c *AxonopsHttpClient) CreateOrUpdateAlertRule(ctx context.Context, clusterType, clusterName string, rule MetricAlertRule) error {
	payloadJson, err := json.Marshal(rule)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/alert-rules/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return fmt.Errorf("failed to create POST request for url %v: %w", url, err)
	}

	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJson)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send POST request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 200 || resp.StatusCode == 201 || resp.StatusCode == 204 {
		return nil
	} else {
		return fmt.Errorf("failed to create/update alert rule: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}
}

func (c *AxonopsHttpClient) DeleteAlertRule(ctx context.Context, clusterType, clusterName, alertID string) error {
	url := fmt.Sprintf("%s://%s/%s/alert-rules/%s/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName), esc(alertID))

	req, err := http.NewRequestWithContext(ctx, "DELETE", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create DELETE request for url %v: %w", url, err)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.doDeleteWithRetry(req, nil)
	if err != nil {
		return fmt.Errorf("failed to send DELETE request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if isDeleteSuccess(resp.StatusCode) {
		return nil
	}
	return fmt.Errorf("failed to delete alert rule: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
}

// Dashboard Template types and methods

type DashboardTemplateResponse struct {
	Dashboards []Dashboard `json:"dashboards"`
}

type Dashboard struct {
	UUID   string           `json:"uuid"`
	Name   string           `json:"name"`
	Panels []DashboardPanel `json:"panels"`
}

type DashboardPanel struct {
	UUID    string                `json:"uuid"`
	Title   string                `json:"title"`
	Type    string                `json:"type,omitempty"`
	Details DashboardPanelDetails `json:"details,omitempty"`
}

type DashboardPanelDetails struct {
	Queries []DashboardPanelQuery `json:"queries,omitempty"`
}

type DashboardPanelQuery struct {
	Query string `json:"query"`
}

func (c *AxonopsHttpClient) GetDashboardTemplates(ctx context.Context, clusterType, clusterName string) (*DashboardTemplateResponse, error) {
	url := fmt.Sprintf("%s://%s/%s/dashboardtemplate/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, url)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("failed to get dashboard templates: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}

	var response DashboardTemplateResponse
	if err := json.Unmarshal(bodyBytes, &response); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &response, nil
}

// FindDashboardByName finds a dashboard by its name in the template response.
func FindDashboardByName(templates *DashboardTemplateResponse, name string) *Dashboard {
	for i, dash := range templates.Dashboards {
		if dash.Name == name {
			return &templates.Dashboards[i]
		}
	}
	return nil
}

// FindPanelByTitle finds a panel by its title within a dashboard.
// If multiple panels match, it prefers one with queries or of type events_timeline.
func FindPanelByTitle(dash *Dashboard, title string) *DashboardPanel {
	var candidates []*DashboardPanel
	for i, panel := range dash.Panels {
		if panel.Title == title {
			candidates = append(candidates, &dash.Panels[i])
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	if len(candidates) == 1 {
		return candidates[0]
	}
	// Multiple matches: prefer one with queries, then events_timeline
	for _, c := range candidates {
		if len(c.Details.Queries) > 0 {
			return c
		}
	}
	for _, c := range candidates {
		if c.Type == "events_timeline" {
			return c
		}
	}
	return candidates[0]
}

// Alert Route (Integration Routing) types and methods

type IntegrationsResponse struct {
	Definitions []IntegrationDefinition `json:"Definitions"`
	Routings    []IntegrationRouting    `json:"Routings"`
}

type IntegrationDefinition struct {
	ID     string            `json:"ID"`
	Type   string            `json:"Type"`
	Params map[string]string `json:"Params"`
}

type IntegrationRouting struct {
	Type            string             `json:"Type"`
	Routing         []IntegrationRoute `json:"Routing"`
	OverrideInfo    bool               `json:"OverrideInfo"`
	OverrideWarning bool               `json:"OverrideWarning"`
	OverrideError   bool               `json:"OverrideError"`
}

type IntegrationRoute struct {
	ID       string `json:"ID"`
	Severity string `json:"Severity"`
}

type OverridePayload struct {
	Value bool `json:"value"`
}

func (c *AxonopsHttpClient) GetIntegrations(ctx context.Context, clusterType, clusterName string) (*IntegrationsResponse, error) {
	url := fmt.Sprintf("%s://%s/%s/integrations/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, url)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 200 {
		var result IntegrationsResponse
		if err := json.Unmarshal(bodyBytes, &result); err != nil {
			return nil, fmt.Errorf("failed to decode response: %w", err)
		}
		return &result, nil
	} else {
		return nil, fmt.Errorf("failed to get integrations: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}
}

func (c *AxonopsHttpClient) SetIntegrationOverride(ctx context.Context, clusterType, clusterName, routeType, severity string, value bool) error {
	payload := OverridePayload{Value: value}
	payloadJson, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/integrations-override/%s/%s/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName), esc(routeType), esc(severity))

	req, err := http.NewRequestWithContext(ctx, "PUT", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return fmt.Errorf("failed to create PUT request for url %v: %w", url, err)
	}

	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJson)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send PUT request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 204 || resp.StatusCode == 200 {
		return nil
	} else {
		return fmt.Errorf("failed to set integration override: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}
}

func (c *AxonopsHttpClient) AddIntegrationRoute(ctx context.Context, clusterType, clusterName, routeType, severity, integrationID string) error {
	url := fmt.Sprintf("%s://%s/%s/integrations-routing/%s/%s/%s/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName), esc(routeType), esc(severity), esc(integrationID))

	req, err := http.NewRequestWithContext(ctx, "POST", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create POST request for url %v: %w", url, err)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send POST request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 200 || resp.StatusCode == 201 || resp.StatusCode == 204 {
		return nil
	} else {
		return fmt.Errorf("failed to add integration route: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}
}

func (c *AxonopsHttpClient) RemoveIntegrationRoute(ctx context.Context, clusterType, clusterName, routeType, severity, integrationID string) error {
	url := fmt.Sprintf("%s://%s/%s/integrations-routing/%s/%s/%s/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName), esc(routeType), esc(severity), esc(integrationID))

	req, err := http.NewRequestWithContext(ctx, "DELETE", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create DELETE request for url %v: %w", url, err)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send DELETE request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 204 || resp.StatusCode == 200 {
		return nil
	} else {
		return fmt.Errorf("failed to remove integration route: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
	}
}

// Integration definition CRUD methods

type IntegrationPayload struct {
	ID     string            `json:"id,omitempty"`
	Type   string            `json:"type"`
	Params map[string]string `json:"params"`
}

func (c *AxonopsHttpClient) CreateOrUpdateIntegration(ctx context.Context, clusterType, clusterName string, payload IntegrationPayload) error {
	payloadJson, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	url := fmt.Sprintf("%s://%s/%s/integrations/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(payloadJson))
	if err != nil {
		return fmt.Errorf("failed to create POST request for url %v: %w", url, err)
	}

	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJson)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send POST request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 200 || resp.StatusCode == 201 || resp.StatusCode == 204 {
		return nil
	}
	return fmt.Errorf("failed to create/update integration: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
}

func (c *AxonopsHttpClient) DeleteIntegration(ctx context.Context, clusterType, clusterName, integrationID string) error {
	url := fmt.Sprintf("%s://%s/%s/integrations/%s/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName), esc(integrationID))

	req, err := http.NewRequestWithContext(ctx, "DELETE", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create DELETE request for url %v: %w", url, err)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.doDeleteWithRetry(req, nil)
	if err != nil {
		return fmt.Errorf("failed to send DELETE request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if isDeleteSuccess(resp.StatusCode) {
		return nil
	}
	return fmt.Errorf("failed to delete integration: status %d for url %v, body: %s", resp.StatusCode, url, string(bodyBytes))
}

// Scheduled Repair types and methods

type ScheduledRepairParams struct {
	Keyspace            string   `json:"keyspace"`
	Tables              []string `json:"tables"`
	BlacklistedTables   []string `json:"blacklistedTables"`
	Nodes               []string `json:"nodes"`
	SegmentsPerNode     int      `json:"segmentsPerNode"`
	Segmented           bool     `json:"segmented"`
	Incremental         bool     `json:"incremental"`
	JobThreads          int      `json:"jobThreads"`
	Schedule            bool     `json:"schedule"`
	ScheduleExpr        string   `json:"scheduleExpr"`
	PrimaryRange        bool     `json:"primaryRange"`
	Parallelism         string   `json:"parallelism"`
	OptimiseStreams     bool     `json:"optimiseStreams"`
	SpecificDataCenters []string `json:"specificDataCenters"`
	Tag                 string   `json:"tag"`
	Paxos               string   `json:"paxos"`
	SkipPaxos           bool     `json:"skipPaxos"`
	PaxosOnly           bool     `json:"paxosOnly"`
}

type ScheduledRepairEntry struct {
	ID     string `json:"ID"`
	Params []ScheduledRepairParams
}

type scheduledRepairEntryRaw struct {
	ID     string          `json:"ID"`
	Params json.RawMessage `json:"Params"`
}

type ScheduledRepairsResponse struct {
	ScheduledRepairs []ScheduledRepairEntry
}

type scheduledRepairsResponseRaw struct {
	ScheduledRepairs []scheduledRepairEntryRaw `json:"ScheduledRepairs"`
}

func (c *AxonopsHttpClient) GetScheduledRepairs(ctx context.Context, clusterName string) (*ScheduledRepairsResponse, error) {
	reqURL := fmt.Sprintf("%s://%s/%s/repair/%s/cassandra/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("creating GET request for %s: %w", reqURL, err)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("failed to get scheduled repairs: status %d for url %v, body: %s", resp.StatusCode, reqURL, string(bodyBytes))
	}

	var raw scheduledRepairsResponseRaw
	if err := json.Unmarshal(bodyBytes, &raw); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	result := &ScheduledRepairsResponse{}
	for _, entry := range raw.ScheduledRepairs {
		parsed := ScheduledRepairEntry{ID: entry.ID}

		if len(entry.Params) > 0 {
			// Params can be a JSON array or a JSON string containing an array
			var params []ScheduledRepairParams
			if err := json.Unmarshal(entry.Params, &params); err != nil {
				var paramsStr string
				if err2 := json.Unmarshal(entry.Params, &paramsStr); err2 == nil {
					_ = json.Unmarshal([]byte(paramsStr), &params)
				}
			}
			parsed.Params = params
		}

		result.ScheduledRepairs = append(result.ScheduledRepairs, parsed)
	}

	return result, nil
}

func (c *AxonopsHttpClient) CreateScheduledRepair(ctx context.Context, clusterName string, params ScheduledRepairParams) error {
	payloadJSON, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	reqURL := fmt.Sprintf("%s://%s/%s/addrepair/%s/cassandra/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "POST", reqURL, bytes.NewBuffer(payloadJSON))
	if err != nil {
		return fmt.Errorf("creating POST request for %s: %w", reqURL, err)
	}

	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJSON)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send POST request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 200 || resp.StatusCode == 201 {
		return nil
	}
	return fmt.Errorf("failed to create scheduled repair: status %d for url %v, body: %s", resp.StatusCode, reqURL, string(bodyBytes))
}

func (c *AxonopsHttpClient) DeleteScheduledRepair(ctx context.Context, clusterName string, repairID string) error {
	reqURL := fmt.Sprintf("%s://%s/%s/cassandrascheduledrepair/%s/cassandra/%s?id=%s",
		c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), url.QueryEscape(repairID))

	req, err := http.NewRequestWithContext(ctx, "DELETE", reqURL, nil)
	if err != nil {
		return fmt.Errorf("creating DELETE request for %s: %w", reqURL, err)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.doDeleteWithRetry(req, nil)
	if err != nil {
		return fmt.Errorf("failed to send DELETE request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if isDeleteSuccess(resp.StatusCode) {
		return nil
	}
	return fmt.Errorf("failed to delete scheduled repair: status %d for url %v, body: %s", resp.StatusCode, reqURL, string(bodyBytes))
}

func FindScheduledRepairByTag(repairs *ScheduledRepairsResponse, tag string) *ScheduledRepairEntry {
	if repairs == nil || repairs.ScheduledRepairs == nil {
		return nil
	}
	for i, repair := range repairs.ScheduledRepairs {
		if len(repair.Params) > 0 && repair.Params[0].Tag == tag {
			return &repairs.ScheduledRepairs[i]
		}
	}
	return nil
}

func FindIntegrationByNameAndType(integrations *IntegrationsResponse, name, intType string) *IntegrationDefinition {
	if integrations == nil {
		return nil
	}
	for i, def := range integrations.Definitions {
		if strings.EqualFold(def.Type, intType) && strings.EqualFold(def.Params["name"], name) {
			return &integrations.Definitions[i]
		}
	}
	return nil
}

// Silence Window types and methods

type SilenceWindow struct {
	ID          string   `json:"ID"`
	Active      bool     `json:"Active"`
	CronExpr    string   `json:"CronExpr"`
	IsRecurring bool     `json:"IsRecurring"`
	Duration    string   `json:"Duration"`
	DCs         []string `json:"DCs"`
	Note        string   `json:"Note,omitempty"`
}

func (c *AxonopsHttpClient) GetSilenceWindows(ctx context.Context, clusterType, clusterName string) ([]SilenceWindow, error) {
	reqURL := fmt.Sprintf("%s://%s/%s/silenceWindow/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET request: %w for url %v", err, reqURL)
	}

	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, nil)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("failed to get silence windows: status %d for url %v, body: %s", resp.StatusCode, reqURL, string(bodyBytes))
	}

	var result []SilenceWindow
	if err := json.Unmarshal(bodyBytes, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return result, nil
}

func (c *AxonopsHttpClient) CreateSilenceWindow(ctx context.Context, clusterType, clusterName string, silence SilenceWindow) error {
	payloadJSON, err := json.Marshal(silence)
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	reqURL := fmt.Sprintf("%s://%s/%s/silenceWindow/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))

	req, err := http.NewRequestWithContext(ctx, "POST", reqURL, bytes.NewBuffer(payloadJSON))
	if err != nil {
		return fmt.Errorf("failed to create POST request for url %v: %w", reqURL, err)
	}

	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJSON)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send POST request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if resp.StatusCode == 200 || resp.StatusCode == 201 || resp.StatusCode == 204 {
		return nil
	}
	return fmt.Errorf("failed to create silence window: status %d for url %v, body: %s", resp.StatusCode, reqURL, string(bodyBytes))
}

func (c *AxonopsHttpClient) DeleteSilenceWindow(ctx context.Context, clusterType, clusterName, silenceID string) error {
	reqURL := fmt.Sprintf("%s://%s/%s/silenceWindow/%s/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName), esc(silenceID))

	// The API expects the ID in the body as an array
	payloadJSON, err := json.Marshal([]string{silenceID})
	if err != nil {
		return fmt.Errorf("failed to encode JSON payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "DELETE", reqURL, bytes.NewBuffer(payloadJSON))
	if err != nil {
		return fmt.Errorf("failed to create DELETE request for url %v: %w", reqURL, err)
	}

	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", c.tokenType+" "+c.apiKey)
	}

	debugRequest(req, payloadJSON)

	resp, err := c.doDeleteWithRetry(req, payloadJSON)
	if err != nil {
		return fmt.Errorf("failed to send DELETE request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	debugResponse(resp, bodyBytes)

	if isDeleteSuccess(resp.StatusCode) {
		return nil
	}
	return fmt.Errorf("failed to delete silence window: status %d for url %v, body: %s", resp.StatusCode, reqURL, string(bodyBytes))
}

func FindSilenceWindowByID(silences []SilenceWindow, id string) *SilenceWindow {
	for i, silence := range silences {
		if silence.ID == id {
			return &silences[i]
		}
	}
	return nil
}

func FindSilenceWindowByCronExpr(silences []SilenceWindow, cronExpr string) *SilenceWindow {
	for i, silence := range silences {
		if silence.CronExpr == cronExpr {
			return &silences[i]
		}
	}
	return nil
}

// ListConnectors returns every connector registered in a Kafka Connect
// cluster, keyed by connector name, including runtime status.
func (c *AxonopsHttpClient) ListConnectors(ctx context.Context, clusterName, connectClusterName string) (map[string]ConnectorListEntry, error) {
	reqURL := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/connect/%s/connectors", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName), esc(connectClusterName))
	status, body, err := c.doJSON(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	if status != 200 {
		return nil, fmt.Errorf("failed to list connectors: status %d for url %v, body: %s", status, reqURL, string(body))
	}
	var result ConnectorsListResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to decode connectors response: %w", err)
	}
	if result.Connectors == nil {
		result.Connectors = map[string]ConnectorListEntry{}
	}
	return result.Connectors, nil
}

// Cluster inventory types and methods

// OrgsResponse is the org -> cluster type -> cluster hierarchy returned by
// GET /api/v1/orgs, filtered by the caller's permissions.
type OrgsResponse struct {
	Orgs []OrgNode `json:"children"`
}

type OrgNode struct {
	Name  string            `json:"name"`
	Types []ClusterTypeNode `json:"children"`
}

type ClusterTypeNode struct {
	Name     string        `json:"name"`
	Clusters []ClusterNode `json:"children"`
}

// ClusterNode is a single cluster. Status is the alert RAG level:
// 0 green, 1 amber, 2 red.
type ClusterNode struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Status int    `json:"status"`
}

// ClusterSummary is a flattened cluster entry for one organisation.
type ClusterSummary struct {
	Name   string
	Type   string
	Status int
}

// ListClusters returns every cluster in the configured organisation that the
// API key can see.
func (c *AxonopsHttpClient) ListClusters(ctx context.Context) ([]ClusterSummary, error) {
	reqURL := fmt.Sprintf("%s://%s/%s/orgs", c.protocol, c.axonopsHost, axonops_api_version)
	status, body, err := c.doJSON(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	if status != 200 {
		return nil, fmt.Errorf("failed to list clusters: status %d for url %v, body: %s", status, reqURL, string(body))
	}
	var result OrgsResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to decode orgs response: %w", err)
	}
	clusters := []ClusterSummary{}
	for _, org := range result.Orgs {
		if org.Name != c.orgid {
			continue
		}
		for _, t := range org.Types {
			for _, cl := range t.Clusters {
				clusterType := t.Name
				if clusterType == "" {
					clusterType = cl.Type
				}
				clusters = append(clusters, ClusterSummary{Name: cl.Name, Type: clusterType, Status: cl.Status})
			}
		}
	}
	return clusters, nil
}

// ClusterNodeInfo is a node (agent) as returned by GET /api/v1/nodes. Details
// holds a reduced inventory: agent_version, comp_releaseVersion, rack,
// human_readable_identifier, node_type, host_Platform, ...
type ClusterNodeInfo struct {
	HostID  string            `json:"host_id"`
	Org     string            `json:"org"`
	Type    string            `json:"type"`
	Cluster string            `json:"cluster"`
	DC      string            `json:"DC"`
	HostIP  string            `json:"HostIP"`
	Details map[string]string `json:"Details"`
	Active  bool              `json:"active"`
}

// GetClusterNodes returns every node registered in a cluster.
func (c *AxonopsHttpClient) GetClusterNodes(ctx context.Context, clusterType, clusterName string) ([]ClusterNodeInfo, error) {
	reqURL := fmt.Sprintf("%s://%s/%s/nodes/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))
	status, body, err := c.doJSON(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	if status != 200 {
		return nil, fmt.Errorf("failed to get nodes: status %d for url %v, body: %s", status, reqURL, string(body))
	}
	var nodes []ClusterNodeInfo
	if err := json.Unmarshal(body, &nodes); err != nil {
		return nil, fmt.Errorf("failed to decode nodes response: %w", err)
	}
	return nodes, nil
}

type CassandraTable struct {
	Name string `json:"Name,omitempty"`
}

type CassandraKeyspace struct {
	Name                string           `json:"Name,omitempty"`
	Tables              []CassandraTable `json:"Tables,omitempty"`
	ReplicationStrategy string           `json:"ReplicationStrategy,omitempty"`
	ReplicationFactor   int32            `json:"ReplicationFactor,omitempty"`
	ReplicationParams   string           `json:"ReplicationParams,omitempty"`
	System              bool             `json:"System,omitempty"`
}

// GetKeyspaces returns the keyspaces of a Cassandra or DSE cluster. The API
// returns them in no particular order.
func (c *AxonopsHttpClient) GetKeyspaces(ctx context.Context, clusterType, clusterName string) ([]CassandraKeyspace, error) {
	reqURL := fmt.Sprintf("%s://%s/%s/keyspaces/%s/%s/%s", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterType), esc(clusterName))
	status, body, err := c.doJSON(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	if status != 200 {
		return nil, fmt.Errorf("failed to get keyspaces: status %d for url %v, body: %s", status, reqURL, string(body))
	}
	var keyspaces []CassandraKeyspace
	if err := json.Unmarshal(body, &keyspaces); err != nil {
		return nil, fmt.Errorf("failed to decode keyspaces response: %w", err)
	}
	return keyspaces, nil
}

type SchemaSubjectsResponse struct {
	Subjects []string `json:"subjects"`
}

// GetSchemaSubjects lists the schema registry subjects of a Kafka cluster.
// Soft-deleted subjects are included only when includeDeleted is true.
func (c *AxonopsHttpClient) GetSchemaSubjects(ctx context.Context, clusterName string, includeDeleted bool) ([]string, error) {
	reqURL := fmt.Sprintf("%s://%s/%s/%s/kafka/%s/registry/subjects", c.protocol, c.axonopsHost, axonops_api_version, esc(c.orgid), esc(clusterName))
	if includeDeleted {
		reqURL += "?addDeleted=true"
	}
	status, body, err := c.doJSON(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	if status != 200 {
		return nil, fmt.Errorf("failed to list schema subjects: status %d for url %v, body: %s", status, reqURL, string(body))
	}
	var result SchemaSubjectsResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to decode schema subjects response: %w", err)
	}
	return result.Subjects, nil
}
