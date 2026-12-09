package llm

// SetOpenRouterEndpointForTest points a real OpenRouterClient at a test server
// so external test packages (llm_test) can drive the production client end to
// end. Compiled only into this package's test binary. [F1209-37]
func SetOpenRouterEndpointForTest(c *OpenRouterClient, u string) { c.setEndpoint(u) }
