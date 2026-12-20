//go:build !windows

package main

type noopWFPBackend struct{}

func newPlatformWFPBackend() WFPBackend {
	return &noopWFPBackend{}
}

func (b *noopWFPBackend) Name() string          { return "noop_non_windows" }
func (b *noopWFPBackend) IsDynamicSession() bool { return false }
func (b *noopWFPBackend) ApplyRules(rules []WFPRuleSpec, dryRun bool) (WFPApplyResult, error) {
	permCnt, blkCnt := countWFPRuleActions(rules)
	return WFPApplyResult{
		TotalApplied:  len(rules),
		PermitApplied: permCnt,
		BlockApplied:  blkCnt,
	}, nil
}
func (b *noopWFPBackend) ClearAll() error       { return nil }
func (b *noopWFPBackend) CleanupOrphans() error { return nil }
func (b *noopWFPBackend) HealthCheck() error    { return nil }
func (b *noopWFPBackend) Close() error          { return nil }

func CleanupOrphanedWFPRules() error { return nil }
