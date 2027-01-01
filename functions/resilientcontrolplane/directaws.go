package main

import (
	"context"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/crossplane/function-sdk-go/errors"
)

type ssmClient = *ssm.Client

// readParameterTags reads the tags of an SSM parameter. It needs
// ssm:ListTagsForResource, which doesn't give access to the value.
func (c *clouds) readParameterTags(ctx context.Context, name, region string) (map[string]string, error) {
	client, err := c.ssm.get(region, func() (ssmClient, error) { return newSSMClient(ctx, region, c.transport) })
	if err != nil {
		return nil, err
	}
	out, err := client.ListTagsForResource(ctx, &ssm.ListTagsForResourceInput{
		ResourceType: types.ResourceTypeForTaggingParameter,
		ResourceId:   aws.String(name),
	})
	if err != nil {
		return nil, errors.Wrapf(err, "cannot list the tags of the SSM parameter %s in %s", name, region)
	}
	tags := make(map[string]string, len(out.TagList))
	for _, t := range out.TagList {
		tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return tags, nil
}

func newSSMClient(ctx context.Context, region string, transport http.RoundTripper) (ssmClient, error) {
	options := []func(*config.LoadOptions) error{
		// The credentials come from the region of the Pod where the environment says
		// which one that is. The peer's may be down.
		config.WithDefaultRegion(region),
		config.WithRetryer(func() aws.Retryer { return aws.NopRetryer{} }),
	}
	if transport != nil {
		options = append(options, config.WithHTTPClient(&http.Client{Transport: transport}))
	}
	cfg, err := config.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return nil, errors.Wrap(err, "cannot configure the AWS client")
	}
	return ssm.NewFromConfig(cfg, func(o *ssm.Options) { o.Region = region }), nil
}
