// Package phoneenv resolves user-managed variables only at local process launch.
// No values travel through bridge HTTP requests, command arguments or config files.
package phoneenv

import (
	"os/exec"
	"strings"
)

func Apply(cmd *exec.Cmd, scope string) error {
	values, err := read(scope)
	if err != nil {
		return err
	}
	if len(values) != 0 {
		cmd.Env = merge(cmd.Environ(), values)
	}
	return nil
}

func merge(base []string, values map[string]string) []string {
	env := make([]string, 0, len(base)+len(values))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := values[key]; !replaced {
			env = append(env, entry)
		}
	}
	for key, value := range values {
		env = append(env, key+"="+value)
	}
	return env
}
