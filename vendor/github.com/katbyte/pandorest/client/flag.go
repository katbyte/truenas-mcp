package client

import (
	"fmt"
	"strings"
)

// Flag is a yes or no from a server that may write one as 1 or 0, or as text, as Proxmox VE does. It reads true, false, 1, 0 and any
// of those in quotes, and is written as true or false. It is a bool underneath, so `if record.Enabled` reads as it would for one.
type Flag bool

// UnmarshalJSON reads a yes or no however the server wrote it. A null leaves the flag as it was.
func (f *Flag) UnmarshalJSON(b []byte) error {
	switch s := strings.Trim(strings.TrimSpace(string(b)), `"`); s {
	case "true", "1":
		*f = true
	case "false", "0":
		*f = false
	case jsonNull:
	default:
		return fmt.Errorf("a yes or no is true, false, 1 or 0, and %s is none of them", b)
	}

	return nil
}

// OneOrZero is a yes or no as such a server takes one in a query: "1" or "0". Proxmox VE refuses true and false there.
func OneOrZero(yes bool) string { //nolint:revive // the yes or no is the value written, not a switch on what to do
	if yes {
		return "1"
	}

	return "0"
}
