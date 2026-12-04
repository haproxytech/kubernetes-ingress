package api

import (
	"errors"
	"fmt"
	"strings"
)

// The pinned native transport discards read errors and trims response framing.
// A following command's recognizable reply proves the preceding command ended,
// even when that command legitimately had an empty success reply. show info is
// also available on older HAProxy versions which do not support the echo CLI.
const runtimeCompletionCommand = ";show info"

type runtimeCommandError struct {
	message string
}

func (e *runtimeCommandError) Error() string {
	return "runtime command failed: " + e.message
}

func rawRuntimeError(result string) error {
	for _, line := range strings.Split(result, "\n") {
		line = strings.TrimSpace(line)
		if len(line) >= 4 {
			switch line[:4] {
			case "[3]:", "[2]:", "[1]:", "[0]:":
				return &runtimeCommandError{message: strings.TrimSpace(line[4:])}
			}
		}
	}
	return nil
}

func runtimeTargetAbsent(err error) bool {
	var commandError *runtimeCommandError
	if !errors.As(err, &commandError) {
		return false
	}
	switch commandError.message {
	case "Can't find backend.", "No such backend.", "No such server.":
		return true
	}
	return false
}

func runtimeServerTarget(backendName, serverName string) (string, error) {
	for _, name := range []string{backendName, serverName} {
		if name == "" || strings.ContainsAny(name, " \t\r\n;/") {
			return "", fmt.Errorf("invalid runtime backend/server name %q", name)
		}
	}
	return backendName + "/" + serverName, nil
}

func (c *clientNative) executeServerCommand(command string) (string, error) {
	if strings.ContainsAny(command, "\r\n") {
		return "", errors.New("invalid newline in runtime server command")
	}
	runtime, err := c.nativeAPI.Runtime()
	if err != nil {
		return "", err
	}
	result, err := runtime.ExecuteRaw(strings.TrimRight(command, ";") + runtimeCompletionCommand)
	if err != nil {
		return "", err
	}

	// Native TrimSpace removes leading empty replies. For a silent command,
	// the complete response therefore starts directly with the info trailer.
	body, info := "", result
	if !strings.HasPrefix(info, "Name: ") {
		boundary := strings.LastIndex(result, "\n\nName: ")
		if boundary < 0 {
			return "", fmt.Errorf("incomplete runtime reply for %q", command)
		}
		body, info = result[:boundary], result[boundary+2:]
	}
	name, version, found := strings.Cut(info, "\n")
	if !found || strings.TrimSpace(strings.TrimPrefix(name, "Name: ")) == "" ||
		!strings.HasPrefix(version, "Version: ") || strings.TrimSpace(strings.TrimPrefix(strings.SplitN(version, "\n", 2)[0], "Version: ")) == "" {
		return "", fmt.Errorf("incomplete runtime completion reply for %q", command)
	}
	if err := rawRuntimeError(body); err != nil {
		return "", err
	}
	return strings.TrimSpace(body), nil
}
