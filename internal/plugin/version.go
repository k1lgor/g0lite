package plugin

import (
	"math/big"
	"regexp"
	"strings"
)

var (
	versionDigitsRe = regexp.MustCompile(`[0-9]+`)
	versionClauseRe = regexp.MustCompile(`^[0-9][\p{L}\p{N}_.]*$`)
)

// versionNumbers turns a version such as `1.2.0` into numbers to compare;
// zeros at its end say nothing.
func versionNumbers(text string) []*big.Int {
	parts := versionDigitsRe.FindAllString(text, -1)
	nums := make([]*big.Int, 0, len(parts))
	for _, part := range parts {
		n := new(big.Int)
		n.SetString(part, 10)
		nums = append(nums, n)
	}
	for len(nums) > 0 && nums[len(nums)-1].Sign() == 0 {
		nums = nums[:len(nums)-1]
	}
	return nums
}

func compareVersions(a, b []*big.Int) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if c := a[i].Cmp(b[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}

// Satisfies reports whether a version meets a requirement such as `>=1.2,<2`:
// comparisons joined by commas, a bare version means `>=`, an empty requirement
// or `*` means anything, and a clause that cannot be read is not met.
func Satisfies(have, wanted string) bool {
	for _, clause := range strings.Split(wanted, ",") {
		c := strings.TrimSpace(clause)
		if c == "" || c == "*" {
			continue
		}
		op := ">="
		for _, candidate := range []string{">=", "<=", "==", "!=", ">", "<"} {
			if strings.HasPrefix(c, candidate) {
				op = candidate
				c = c[len(candidate):]
				break
			}
		}
		c = strings.TrimSpace(c)
		if !versionClauseRe.MatchString(c) {
			return false
		}
		cmp := compareVersions(versionNumbers(have), versionNumbers(c))
		switch op {
		case ">=":
			if cmp < 0 {
				return false
			}
		case "<=":
			if cmp > 0 {
				return false
			}
		case "==":
			if cmp != 0 {
				return false
			}
		case "!=":
			if cmp == 0 {
				return false
			}
		case ">":
			if cmp <= 0 {
				return false
			}
		case "<":
			if cmp >= 0 {
				return false
			}
		}
	}
	return true
}
