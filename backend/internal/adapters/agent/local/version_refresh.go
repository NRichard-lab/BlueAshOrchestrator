package local

// SupportsTerminalVersionRefresh declares unattended exact-conversation resume.
// The local harness is a linked coding CLI pointed at a local model endpoint: it
// has no version of its own to refresh to, and AO holds no proof that the linked
// CLI resumes the exact conversation.
func (*Plugin) SupportsTerminalVersionRefresh() bool { return false }
