package redact

// SecretName says that a variable with this name has its value hidden.
func SecretName(name string) bool { return secretKey.MatchString(name) }
