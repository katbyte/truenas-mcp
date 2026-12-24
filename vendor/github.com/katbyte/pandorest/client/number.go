package client

import (
	"bytes"
	"fmt"
	"strconv"
)

// Integer is a whole number from a server that may write one as text, "3" for 3, as Proxmox VE does in places. It reads both and is
// written as a number. It is an int64 underneath, so int(job.KeepLast) gives a plain one.
type Integer int64

// UnmarshalJSON reads a whole number written as a number or as text. A null leaves it as it was.
func (w *Integer) UnmarshalJSON(b []byte) error {
	text := string(bytes.Trim(bytes.TrimSpace(b), `"`))
	if text == jsonNull {
		return nil
	}

	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return fmt.Errorf("%s is not a whole number, written as one or as text", b)
	}
	*w = Integer(n)

	return nil
}

// Decimal is a number from a server that may write one as text, "0.41" for 0.41. It reads both and is written as a number. It is a
// float64 underneath.
type Decimal float64

// UnmarshalJSON reads a number written as a number or as text. A null leaves it as it was.
func (d *Decimal) UnmarshalJSON(b []byte) error {
	text := string(bytes.Trim(bytes.TrimSpace(b), `"`))
	if text == jsonNull {
		return nil
	}

	n, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return fmt.Errorf("%s is not a number, written as one or as text", b)
	}
	*d = Decimal(n)

	return nil
}
