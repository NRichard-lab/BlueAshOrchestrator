//go:build !windows

package memories

func removableDrive(string) bool { return false }
