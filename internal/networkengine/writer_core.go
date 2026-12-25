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
