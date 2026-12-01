package runtime

// AppendHTTPRequestBody retains bytes written before a stream-backed request
// starts. The buffered bytes share the same quotas and snapshot as SetHTTPRequest.
func (n *Network) AppendHTTPRequestBody(owner OwnerID, id ServiceID, data []byte) error {
	request, err := n.request(owner, id)
	if err != nil {
		return err
	}
	if request.state != ConnectionNew {
		return ErrInvalidState
	}
	if err := n.checkAppend(uint64(len(request.requestBody)), uint64(len(data))); err != nil {
		return err
	}
	request.requestBody = append(request.requestBody, data...)
	return nil
}

// BeginHTTPStream commits the guest's final request metadata and the body
// accumulated across output-stream writes.
func (n *Network) BeginHTTPStream(owner OwnerID, id ServiceID, method string, headers []HTTPProperty) error {
	request, err := n.request(owner, id)
	if err != nil {
		return err
	}
	if err = n.SetHTTPRequest(owner, id, method, headers, request.requestBody); err != nil {
		return err
	}
	return n.BeginHTTP(owner, id)
}
