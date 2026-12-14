package types

// KnowledgeQuery selects graph matches. Text is search data. Only Expression
// uses the CLI grammar, and it must stand alone.
type KnowledgeQuery struct {
	Text       string       `json:"text,omitempty"`
	Kinds      []string     `json:"kinds,omitempty"`
	Projects   []string     `json:"projects,omitempty"`
	IDPattern  string       `json:"id_pattern,omitempty"`
	Languages  []string     `json:"languages,omitempty"`
	Families   []string     `json:"families,omitempty"`
	Touches    []RelationID `json:"touches,omitempty"`
	Expression string       `json:"expression,omitempty"`
}

// KnowledgeFocus selects exactly one graph node by ID or workspace path.
type KnowledgeFocus struct {
	ID   string `json:"id,omitempty"`
	Path string `json:"path,omitempty"`
}

// FocusID selects an exact graph ID.
func FocusID(id string) KnowledgeFocus { return KnowledgeFocus{ID: id} }

// FocusPath selects a workspace-relative path.
func FocusPath(path string) KnowledgeFocus { return KnowledgeFocus{Path: path} }

// KnowledgeRelatedOptions bounds a ranked walk. Zero uses the adaptive window.
type KnowledgeRelatedOptions struct {
	Limit int `json:"limit,omitempty"`
}
