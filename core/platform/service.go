package platform

import "time"

// Service is the platform-native service observation entity (P7b annexed, the greatest common denominator of the
// scm+launchd scopes, all strings -- the platform layer does no enum translation; mapping to the business model is the consumer's job). linux
// systemd does not go through this entity: the systemctl argv channel is business-plugin fact
// (Commander injection, testable in Linux CI), not a platform-native surface.
type Service struct {
	Name        string // service name (all operations key on it: SCM service name / launchd label)
	DisplayName string // display name (→ business model Description)
	Status      string // status as-is wording (SCM: Running/Stopped/Start Pending/...)
	StartType   string // autostart state as-is wording (SCM: Automatic/Manual/Disabled/...)
}

// ServiceManager is the platform-native service management surface: enumeration + verbs. Semantics align with SCM (start/stop
// queries first then idempotent, restart waits for the stop to finish before starting, enable/disable changes the autostart state; SCM has
// no reload, and the verb whitelist is narrowed by the caller).
type ServiceManager interface {
	List() ([]Service, error)
	Action(name, action string, timeout time.Duration) error
}
