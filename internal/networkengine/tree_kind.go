package networkengine

// treeFacts are the fixed facts about a tree.
var treeFacts = kindFacts{
	noun:      treeNoun,
	idField:   "tree_id",
	rejection: EventTypeEventRejected,
	known:     treeEventTypes,
}

// treeEventTypes are the event types a tree supports.
var treeEventTypes = map[string]bool{
	EventTypeRootAdded:        true,
	EventTypeNodePlaced:       true,
	EventTypeNodesChanged:     true,
	EventTypeEventRejected:    true,
	EventTypeTankEntryDropped: true,
}
