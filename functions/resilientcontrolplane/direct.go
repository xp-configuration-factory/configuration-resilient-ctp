package main

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/crossplane/function-sdk-go/errors"
	"github.com/crossplane/function-sdk-go/logging"
)

// maxParallelReads is how many heartbeats are read at the same time. With the 20
// members that the XRD allows, all are read in at most two rounds.
const maxParallelReads = 16

// A directReader reads the heartbeats of the peers from their clouds while the
// function runs (spec.heartbeat.read: directApi). The observed resources can be
// as old as the poll interval of their provider, which is 10 minutes by default.
// That is far too long to tell in time that a member is dead.
//
// It only reads, one request for each peer. A function that changed something in
// a cloud would do so again on every run, and also when a user only renders the
// composition.
type directReader struct {
	log   logging.Logger
	cloud tagReader
}

// A tagReader reads the tags of a member's heartbeat from its cloud.
type tagReader interface {
	readTags(ctx context.Context, m member) (map[string]string, error)
}

// readAll returns the tags of every member's heartbeat, in the same order, and
// nil where it couldn't be read. It logs why: a member that waits for a peer that
// can't be read says so in its status, but only the log has the cause.
//
// Every read ends within readTimeout, so all of them do within readTimeout times
// the number of rounds.
func (d *directReader) readAll(ctx context.Context, members []member, h heartbeatParameters) []map[string]string {
	tags := make([]map[string]string, len(members))
	slots := make(chan struct{}, maxParallelReads)
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			read, err := readWithin(ctx, h.readTimeout, d.cloud, m)
			if _, ok := read[h.livenessKey]; err == nil && !ok {
				err = errors.Errorf("it has no tag %s", h.livenessKey)
			}
			if err != nil {
				d.log.Info("Cannot read the heartbeat of a peer", "peer", m.id, "provider", m.provider,
					"region", m.region, "heartbeat", heartbeatName(m), "error", err.Error())
				return
			}
			tags[i] = read
		})
	}
	wg.Wait()
	return tags
}

// readWithin reads the tags of one heartbeat and gives up after the timeout. It
// doesn't rely on the client for that: some get their token without regard to the
// context. What is left behind ends by itself, and a token that it gets late is
// there for the next run.
func readWithin(ctx context.Context, timeout time.Duration, cloud tagReader, m member) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type result struct {
		tags map[string]string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		tags, err := cloud.readTags(ctx, m)
		done <- result{tags, err}
	}()
	select {
	case r := <-done:
		return r.tags, r.err
	case <-ctx.Done():
		return nil, errors.Wrapf(ctx.Err(), "no answer within %s", timeout)
	}
}

// clouds reads heartbeats from AWS, Azure and GCP. The credentials come from the
// environment of the Pod, as usual for the clients of each cloud, so an identity
// that the cloud gives the Pod is enough.
type clouds struct {
	ssm            clients[ssmClient]
	resourceGroups clients[resourceGroupsClient]
	storage        clients[*http.Client]

	// transport replaces the one of every client. Only tests set it.
	transport http.RoundTripper
}

func (c *clouds) readTags(ctx context.Context, m member) (map[string]string, error) {
	switch m.provider {
	case providerAWS:
		return c.readParameterTags(ctx, heartbeatName(m), m.region)
	case providerAzure:
		return c.readResourceGroupTags(ctx, heartbeatName(m))
	case providerGCP:
		return c.readBucketLabels(ctx, heartbeatName(m))
	default:
		return nil, errors.Errorf("heartbeats in %s can't be read", m.provider)
	}
}

// clients keeps the clients of one cloud from one run to the next, and with them
// their tokens and connections.
type clients[T any] struct {
	mu    sync.Mutex
	byKey map[string]T
}

// get returns the client of this key, and makes it when there is none. One that
// can't be made is tried again the next time.
func (c *clients[T]) get(key string, create func() (T, error)) (T, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if client, ok := c.byKey[key]; ok {
		return client, nil
	}
	client, err := create()
	if err != nil {
		return client, err
	}
	if c.byKey == nil {
		c.byKey = map[string]T{}
	}
	c.byKey[key] = client
	return client, nil
}
