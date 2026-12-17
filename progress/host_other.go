//go:build !linux && !darwin

package progress

func host() (string, string) { return "", "" }
