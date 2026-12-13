package shapes

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"sync"
)

// Notes are the shapes of the answers a run hears, safe to note from many calls at once. A sweep given Notes notes every read it calls, and a
// live suite notes what its own connection hears; Save then merges them into the file the import reads.
type Notes struct {
	Rules Rules

	mu     sync.Mutex
	seen   File
	failed error
}

// Note merges the shape of one answer into what has been seen at a place: the method answered, or its verb and path. An answer with nothing
// in it says nothing of its shape and is passed over.
func (n *Notes) Note(place string, answer []byte) {
	if len(bytes.TrimSpace(answer)) == 0 {
		return
	}
	s, err := n.Rules.Of(place, answer)

	n.mu.Lock()
	defer n.mu.Unlock()

	if err != nil {
		n.failed = errors.Join(n.failed, fmt.Errorf("%s: %w", place, err))

		return
	}
	n.merge(place, s)
}

// NoteFile notes that a place answered something that is no JSON: a picture, a log, a download.
func (n *Notes) NoteFile(place string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.merge(place, &Shape{Kinds: []string{NotJSON}})
}

// Fail stops Save, for a run that heard something it should not have, such as an answer at an address the document does not have.
func (n *Notes) Fail(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.failed = errors.Join(n.failed, err)
}

// merge adds a shape seen at a place, with the lock held.
func (n *Notes) merge(place string, s *Shape) {
	if n.seen == nil {
		n.seen = File{}
	}
	n.seen[place] = Merge(n.seen[place], s)
}

// Seen is what has been noted so far, by place.
func (n *Notes) Seen() File {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.seen == nil {
		return File{}
	}

	return maps.Clone(n.seen)
}

// Save merges what was noted into the file at path, which need not exist yet. After an answer that could not be read nothing is saved, and
// the error says which: a half-heard run would teach the file a shape the server does not answer.
func (n *Notes) Save(path string) error {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.failed != nil {
		return n.failed
	}

	kept, err := Load(path)
	if err != nil {
		return err
	}
	for place, s := range n.seen {
		kept[place] = Merge(kept[place], s)
	}

	return kept.Save(path)
}
