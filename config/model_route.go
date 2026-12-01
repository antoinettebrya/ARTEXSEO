package config

import "strings"

const DefaultOllamaBaseURL = "http://127.0.0.1:11434/v1"

// ModelEndpoint is the provider and API root actually used for a persisted
// configuration. Resolve code-owned defaults here so a stored key with a blank
// URL cannot be redirected by a later SDK environment fallback.
func ModelEndpoint(provider, baseURL string) (format, root string) {
	root = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	format = strings.TrimSpace(provider)
	switch format {
	case "openai":
		root = strings.TrimRight(strings.TrimSuffix(root, "/chat/completions"), "/")
		if root == "" {
			root = "https://api.openai.com/v1"
		}
	case "openai-responses":
		root = strings.TrimRight(strings.TrimSuffix(root, "/responses"), "/")
		if root == "" {
			root = "https://api.openai.com/v1"
		}
	case "ollama":
		root = strings.TrimRight(strings.TrimSuffix(root, "/chat/completions"), "/")
		if root == "" {
			root = DefaultOllamaBaseURL
		}
		if !strings.HasSuffix(root, "/v1") {
			root += "/v1"
		}
	case "bedrock-gateway":
		root = strings.TrimRight(strings.TrimSuffix(strings.TrimSuffix(root, "/invoke-with-response-stream"), "/invoke"), "/")
	default:
		format = "anthropic"
		root = strings.TrimRight(strings.TrimSuffix(root, "/v1/messages"), "/")
		if root == "" {
			root = "https://api.anthropic.com"
		}
	}
	return format, root
}

func SameModelRoute(providerA, baseA, proxyA, providerB, baseB, proxyB string) bool {
	a, rootA := ModelEndpoint(providerA, baseA)
	b, rootB := ModelEndpoint(providerB, baseB)
	return a == b && rootA == rootB && strings.TrimSpace(proxyA) == strings.TrimSpace(proxyB)
}
