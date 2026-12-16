package hub

import "net/http"

type patterns []string

func (p *patterns) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	*p = append(*p, pattern)
}

// Patterns returns the pattern of each endpoint that Handler serves.
func (h *Hub) Patterns() []string {
	var p patterns
	h.routes(&p)
	return p
}
