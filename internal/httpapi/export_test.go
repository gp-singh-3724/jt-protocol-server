package httpapi

import "github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"

// BuildForTest exposes the catalogue's builders so the tests can check that
// every entry produces a message. It is not part of the package's surface.
func BuildForTest(id string, args map[string]any) (jt808.Body, error) {
	return buildCommand(commandRequest{Type: id, Args: args})
}
