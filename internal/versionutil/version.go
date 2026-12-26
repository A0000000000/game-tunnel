// Package versionutil parses and compares simple semantic versions of the
// form major.minor.patch.
package versionutil

import (
	"fmt"
	"strconv"
	"strings"
)

// Compare returns -1, 0, or 1 according to whether a is older than, equal to,
// or newer than b. Both arguments must have three numeric components.
func Compare(a, b string) (int, error) {
	av, err := parse(a)
	if err != nil {
		return 0, err
	}
	bv, err := parse(b)
	if err != nil {
		return 0, err
	}
	for i := 0; i < len(av); i++ {
		if av[i] < bv[i] {
			return -1, nil
		}
		if av[i] > bv[i] {
			return 1, nil
		}
	}
	return 0, nil
}

// IsValid reports whether s is a major.minor.patch version.
func IsValid(s string) bool {
	_, err := parse(s)
	return err == nil
}

func parse(s string) ([3]int, error) {
	var result [3]int
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return result, fmt.Errorf("version %q must have three numeric components", s)
	}
	for i, part := range parts {
		if part == "" {
			return result, fmt.Errorf("version %q has an empty component", s)
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return result, fmt.Errorf("version %q is not numeric", s)
			}
		}
		value, err := strconv.Atoi(part)
		if err != nil {
			return result, fmt.Errorf("version %q is invalid: %w", s, err)
		}
		result[i] = value
	}
	return result, nil
}
