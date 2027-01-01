package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/crossplane/function-sdk-go/errors"
)

// readBucketLabels reads the labels of a Cloud Storage bucket. It needs
// storage.buckets.get.
//
// This is the one request that Google's own client would send. That client is
// many times the size of this file, and every control plane pulls the image.
func (c *clouds) readBucketLabels(ctx context.Context, name string) (map[string]string, error) {
	client, err := c.storage.get("", func() (*http.Client, error) { return newStorageClient(c.transport) })
	if err != nil {
		return nil, err
	}
	endpoint := "https://storage.googleapis.com/storage/v1/b/" + url.PathEscape(name) + "?fields=labels"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	rsp, err := client.Do(req)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot get the bucket %s", name)
	}
	defer rsp.Body.Close() //nolint:errcheck // it was only read

	var bucket struct {
		Labels map[string]string `json:"labels"`
		Error  struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	err = json.NewDecoder(rsp.Body).Decode(&bucket)
	if rsp.StatusCode != http.StatusOK {
		// With a proxy in between it may not be JSON. The status says enough then.
		return nil, errors.Errorf("cannot get the bucket %s: %s: %s", name, rsp.Status, bucket.Error.Message)
	}
	return bucket.Labels, errors.Wrapf(err, "cannot read the bucket %s", name)
}

func newStorageClient(transport http.RoundTripper) (*http.Client, error) {
	// The client outlives the request that it is made for, so it can't have that
	// one's context.
	ctx := context.Background()
	if transport != nil {
		ctx = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Transport: transport})
	}
	credentials, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/devstorage.read_only")
	if err != nil {
		return nil, errors.Wrap(err, "cannot find Google credentials")
	}
	return oauth2.NewClient(ctx, credentials.TokenSource), nil
}
