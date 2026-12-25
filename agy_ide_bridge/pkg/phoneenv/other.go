//go:build !linux

package phoneenv

import "errors"

func read(string) (map[string]string, error) { return nil, nil }
func Shell([]string) error                   { return errors.New("phone environment unavailable") }
