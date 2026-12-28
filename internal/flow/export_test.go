package flow

// SetAdvisorScanStep runs fn after each ask an AdvisorBatch scan rebuilds, with the engine lock released.
func (e *Engine) SetAdvisorScanStep(fn func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.advisorScanStep = fn
}
