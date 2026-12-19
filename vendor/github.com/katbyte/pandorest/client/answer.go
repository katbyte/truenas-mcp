package client

import (
	"bytes"
	"encoding/json"
)

// ReadAnswer decodes an answer into what into points at, as json.Unmarshal does, counting any long list of big records first so that it is
// not copied over and over as it fills. It is for a connection that decodes a call's answer itself, as a JSON-RPC one does; ReadWhatFits is
// the same with values of the wrong kind left out.
func ReadAnswer(data []byte, into any) error {
	presize(data, into)

	return json.Unmarshal(data, into)
}

// Member is the value under key at the top of a record, as a piece of data itself and no copy of it: a call's result inside the envelope it
// came in, which decoding the envelope into a json.RawMessage would copy whole. The key is matched as it is written, the last one winning as
// it does for the decoder. It answers nil when the key is not there or data is not a record it can follow, and checks nothing else: decode the
// envelope's other fields first, which refuses what is not JSON.
func Member(data []byte, key string) []byte {
	i := skipSpace(data, 0)
	if i >= len(data) || data[i] != '{' {
		return nil
	}

	var found []byte
	i = skipSpace(data, i+1)
	for i < len(data) && data[i] == '"' {
		end := endOfText(data, i)
		if end < 0 {
			return nil
		}
		name := data[i+1 : end-1]

		i = skipSpace(data, end)
		if i >= len(data) || data[i] != ':' {
			return nil
		}
		i = skipSpace(data, i+1)

		next := endOfValue(data, i)
		if next <= i {
			return nil
		}
		if string(name) == key {
			found = bytes.TrimRight(data[i:next], " \t\r\n")
		}

		if i = skipSpace(data, next); i < len(data) && data[i] == ',' {
			i = skipSpace(data, i+1)
		}
	}

	return found
}
