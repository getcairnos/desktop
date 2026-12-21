package main

import "cairnhelper/internal/computecore"

const (
	// CLIModeInferenceOnly locks local CLI engines to pure text inference (tools physically disabled).
	CLIModeInferenceOnly = computecore.CLIModeInferenceOnly
	// CLIModeAgenticAction permits local agentic CLI tool execution strictly for loopback local_agent_cli callers.
	CLIModeAgenticAction = computecore.CLIModeAgenticAction
	// RunnerModeLocalAgentCLI identifies the local host-owner agent runner.
	RunnerModeLocalAgentCLI = computecore.RunnerModeLocalAgentCLI
)

// NormalizeCLIMode delegates to the shared cross-platform computecore package.
func NormalizeCLIMode(raw string) string {
	return computecore.NormalizeCLIMode(raw)
}

// ValidateCLIModeAccess delegates to the shared cross-platform computecore package.
func ValidateCLIModeAccess(cliMode, runnerMode, remoteAddr string) error {
	return computecore.ValidateCLIModeAccess(cliMode, runnerMode, remoteAddr)
}

// ResolveEffectiveDisableTools delegates to the shared cross-platform computecore package.
func ResolveEffectiveDisableTools(cliMode string, cfgDisableTools bool, hasUntrustedWebData bool) bool {
	return computecore.ResolveEffectiveDisableTools(cliMode, cfgDisableTools, hasUntrustedWebData)
}

// WrapUntrustedWebData delegates to the shared cross-platform computecore package.
func WrapUntrustedWebData(content string) string {
	return computecore.WrapUntrustedWebData(content)
}
