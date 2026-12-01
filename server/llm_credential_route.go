package server

import (
	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/config"
)

func sameLLMCredentialRoute(cfg agent.Config, provider, baseURL, proxy string) bool {
	return sameLLMRoute(cfg.Provider(), cfg.BaseURL, cfg.Proxy, provider, baseURL, proxy)
}

func sameLLMRoute(providerA, baseURLA, proxyA, providerB, baseURLB, proxyB string) bool {
	return config.SameModelRoute(providerA, baseURLA, proxyA, providerB, baseURLB, proxyB)
}
