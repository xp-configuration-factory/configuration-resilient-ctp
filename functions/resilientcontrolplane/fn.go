package main

import (
	"context"
	"maps"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/crossplane/function-sdk-go/errors"
	"github.com/crossplane/function-sdk-go/logging"
	fnv1 "github.com/crossplane/function-sdk-go/proto/v1"
	"github.com/crossplane/function-sdk-go/request"
	"github.com/crossplane/function-sdk-go/response"
)

// Function elects a leader among the control planes of a set. It composes the
// heartbeats by which they see each other, and optionally k8gb and a Gslb.
type Function struct {
	fnv1.UnimplementedFunctionRunnerServiceServer

	log    logging.Logger
	now    func() time.Time
	direct *directReader
}

// RunFunction reads the request, composes the resources of a
// ResilientControlPlane and its status, and writes them to the response.
func (f *Function) RunFunction(ctx context.Context, req *fnv1.RunFunctionRequest) (*fnv1.RunFunctionResponse, error) {
	f.log.Info("Running function", "tag", req.GetMeta().GetTag())
	rsp := response.To(req, response.DefaultTTL)

	in, err := newInput(ctx, req, f.now(), f.direct)
	if err != nil {
		response.Fatal(rsp, errors.Wrap(err, errRun))
		return rsp, nil
	}
	out, err := compose(in, defaultComponents(), defaultDecorators())
	if err != nil {
		response.Fatal(rsp, errors.Wrap(err, errRun))
		return rsp, nil
	}
	if err := write(rsp, req, out); err != nil {
		response.Fatal(rsp, errors.Wrap(err, errRun))
		return rsp, nil
	}
	for _, m := range out.messages {
		f.log.Info(m)
		response.Normal(rsp, m)
	}
	return rsp, nil
}

const errRun = "resilience function error"

// write adds the composed resources, the status and the resources to look up to
// what earlier pipeline steps desire. On an error the response's desired state
// stays as it was.
func write(rsp *fnv1.RunFunctionResponse, req *fnv1.RunFunctionRequest, out *output) error {
	desired, err := request.GetDesiredComposedResources(req)
	if err != nil {
		return errors.Wrap(err, "cannot get desired composed resources")
	}
	maps.Copy(desired, out.resources)

	dxr, err := request.GetDesiredCompositeResource(req)
	if err != nil {
		return errors.Wrap(err, "cannot get desired composite resource")
	}
	for path, value := range out.status {
		if err := dxr.Resource.SetValue(path, value); err != nil {
			return errors.Wrapf(err, "cannot set %s", path)
		}
	}

	next := &fnv1.RunFunctionResponse{Desired: &fnv1.State{}}
	if d := rsp.GetDesired(); d != nil {
		next.Desired = proto.Clone(d).(*fnv1.State)
	}
	if err := response.SetDesiredComposedResources(next, desired); err != nil {
		return errors.Wrap(err, "cannot set desired composed resources")
	}
	if err := response.SetDesiredCompositeResource(next, dxr); err != nil {
		return errors.Wrap(err, "cannot set desired composite resource")
	}
	rsp.Desired = next.GetDesired()
	if len(out.lookups) > 0 {
		rsp.Requirements = &fnv1.Requirements{Resources: out.lookups}
	}
	if out.partial {
		// Crossplane calls again at once. A cache of responses must not answer that
		// call with this one, or everything that isn't in it would be deleted.
		rsp.Meta.Ttl = durationpb.New(0)
	}
	return nil
}
