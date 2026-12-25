//go:build !linux || android

package devicelink

// No console fallback on interactive app targets.
func Console([]string) int { return 2 }

func (r *Runtime) startOperator() error { return errStorage }

func Admin([]string) int { return 2 }
