package uptime

// ErrorTexts explains the codes Validate, Create and Update return.
var ErrorTexts = map[string]string{
	"name_required":           "Enter a name",
	"invalid_type":            "Choose a monitor type",
	"target_required":         "Say what to check",
	"invalid_url":             "The address must start with http:// or https://",
	"invalid_interval":        "The interval must be between 10 s and 24 h",
	"invalid_timeout":         "The timeout must be between 1 and 120 s",
	"invalid_retries":         "The consecutive failures before alerting must be between 1 and 20",
	"invalid_retry_interval":  "Retries need at least 5 s",
	"invalid_expected_status": "The expected codes look like 200-299,301",
	"self_dependency":         "A service cannot depend on itself",
	"dependency_cycle":        "That dependency would create a loop",
	"archived":                "This monitor is archived: unarchive it to check it",
	"machine_required":        "The machine is missing",
	"invalid_threshold":       "The threshold needs a metric, value, window (1–240 min) and severity",
	"invalid_domain":          "Write a domain name, such as example.com",
	"invalid_domain_warn":     "The first warning must be between 1 and 365 days before expiry",
	"invalid_method":          "Choose GET, HEAD, POST, PUT, PATCH, DELETE or OPTIONS",
	"invalid_header":          "Each header needs a valid name, used once, and a value on one line",
	"body_too_large":          "The request body can be up to 64 KB",
	"invalid_auth":            "Basic authentication needs a user name without ':'",
	"auth_secret_required":    "Enter the token",
	"secret_needed":           "You changed the address to another server: enter the password, token and secret headers again (Farranest does not send the saved ones to another server)",
	"secrets_unavailable":     "Secrets can't be saved here",
}
