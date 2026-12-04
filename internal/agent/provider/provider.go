package provider

// Provider resource Provider interface
type Provider interface {
	// Type returns the Provider type
	Type() string

	// Call executes an operation
	Call(action string, params map[string]interface{}) (interface{}, error)
}
