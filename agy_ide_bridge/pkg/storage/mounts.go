package storage

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// st_dev alone misses a bind of a directory on the same filesystem.
func mountPoints() (map[string]bool, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		return nil, nil
	}
	data, e := os.ReadFile("/proc/self/mountinfo")
	if e != nil {
		return nil, e
	}
	m := map[string]bool{}
	decode := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 5 {
			m[decode.Replace(fields[4])] = true
		}
	}
	return m, nil
}

func nestedMount(mounts map[string]bool, root, path string) bool {
	for path != root {
		if mounts[path] {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			break
		}
		path = parent
	}
	return false
}
