package model

import (
	"strconv"
	"strings"
)

func ValidSessionShortName(s string) bool {
	if len(s) < 2 || len(s) > 11 || s[0] != 'S' || s[1] < '1' || s[1] > '9' {
		return false
	}
	n, err := strconv.ParseUint(s[1:], 10, 32)
	return err == nil && n > 0 && !strings.ContainsAny(s, "+ -")
}
