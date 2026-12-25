package networkengine

// structureNoun is the word messages use for one kind of structure. The empty
// noun is a tree's.
type structureNoun string

const treeNoun structureNoun = ""

func (n structureNoun) String() string {
	if n == treeNoun {
		return "tree"
	}
	return string(n)
}

// stream returns the name of the event stream of the structure id.
func (n structureNoun) stream(id string) string { return n.String() + "-" + id }

// kindFacts are the fixed facts about one kind of structure.
type kindFacts struct {
	noun      structureNoun
	idField   string          // the payload field that holds the structure's ID
	rejection string          // the event type that rejects the event before it
	known     map[string]bool // the event types catch-up redelivers and replay reads
}

// rejectedEvent is the event a rejection names.
type rejectedEvent struct {
	id        string
	version   int64
	eventType string
}
