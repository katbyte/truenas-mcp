package client

import (
	"encoding/json"
	"fmt"
)

// MarshalTuple writes a record read from a list of set length as that list, its fields in order. A generated record calls it.
func MarshalTuple(items ...any) ([]byte, error) {
	return json.Marshal(items)
}

// UnmarshalTuple reads a list of set length into the places given, item by item. A list shorter than the places leaves the rest
// as they are, and a longer one is an error. A generated record calls it.
func UnmarshalTuple(data []byte, places ...any) error {
	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}
	if len(items) > len(places) {
		return fmt.Errorf("the list has %d items, not %d", len(items), len(places))
	}

	for i, place := range places {
		if i >= len(items) {
			break
		}
		if err := json.Unmarshal(items[i], place); err != nil {
			return fmt.Errorf("item %d: %w", i+1, err)
		}
	}

	return nil
}
