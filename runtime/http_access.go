package runtime

import "strings"

// HTTPResponseHeader looks up a response field without copying unrelated
// requests, sockets, or response bodies from the network snapshot.
func (n *Network) HTTPResponseHeader(owner OwnerID, id ServiceID, name string) (string, bool) {
	request, err := n.request(owner, id)
	if err != nil || request.state != ConnectionConnected {
		return "", false
	}
	value, ok := request.responseHeaders[strings.ToLower(name)]
	return value, ok
}
