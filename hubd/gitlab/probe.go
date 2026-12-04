package gitlab

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"mime"
	"strconv"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

// ProbeRepository verifies HTTPS repository-read access using Git's authenticated
// smart-HTTP ref advertisement. It needs read_repository, not /user, read_api or
// token introspection. Empty repositories are readable too. No metadata fields
// (account, expiry or issuer scopes) are inferred from successful Git access.
func (c *Client) ProbeRepository(ctx context.Context, token, namespace string) error {
	instance, err := CanonicalInstance(c.Instance)
	if err != nil {
		return err
	}
	// Caller validation: keep the Git request within this deployment and exact project.
	if !projectidentity.ValidNamespace(namespace) {
		return errors.New("GitLab project namespace must contain valid group and repository path components")
	}
	data, header, err := c.request(ctx, token, instance+"/"+namespace+".git/info/refs?service=git-upload-pack", true)
	if err != nil {
		return err
	}
	contentType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	// Upstream validation: HTML login pages and dumb-HTTP listings do not prove Git read access.
	if err != nil || contentType != "application/x-git-upload-pack-advertisement" || !validAdvertisement(data) {
		return errors.New("GitLab did not return a valid Git repository read advertisement")
	}
	return nil
}

func validAdvertisement(data []byte) bool {
	const service = "001e# service=git-upload-pack\n0000"
	if !bytes.HasPrefix(data, []byte(service)) {
		return false
	}
	data = data[len(service):]
	packets := 0
	for len(data) >= 4 {
		length, err := strconv.ParseUint(string(data[:4]), 16, 16)
		if err != nil {
			return false
		}
		if length == 0 {
			return len(data) == 4 && packets > 0
		}
		if length < 4 || length > uint64(len(data)) || bytes.HasPrefix(data[4:length], []byte("ERR ")) {
			return false
		}
		// Upstream validation: each advertised ref starts with an object ID, not
		// a protocol error or unrelated packet-framed response.
		objectID, ref, ok := bytes.Cut(data[4:length], []byte(" "))
		if !ok || (len(objectID) != 40 && len(objectID) != 64) || len(ref) == 0 {
			return false
		}
		if _, err := hex.DecodeString(string(objectID)); err != nil {
			return false
		}
		packets++
		data = data[length:]
	}
	return false
}
