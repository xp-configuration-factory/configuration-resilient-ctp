package main

import (
	"context"
	"net/http"
	"os"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources"
	"k8s.io/utils/ptr"

	"github.com/crossplane/function-sdk-go/errors"
)

// envSubscription names the subscription of the heartbeats in Azure. It belongs
// to the credentials, as an AWS account does, and so isn't in the XR.
const envSubscription = "AZURE_SUBSCRIPTION_ID"

type resourceGroupsClient = *armresources.ResourceGroupsClient

// readResourceGroupTags reads the tags of a resource group. It needs
// Microsoft.Resources/subscriptions/resourceGroups/read.
func (c *clouds) readResourceGroupTags(ctx context.Context, name string) (map[string]string, error) {
	subscription := os.Getenv(envSubscription)
	if subscription == "" {
		return nil, errors.Errorf("the variable %s isn't set", envSubscription)
	}
	client, err := c.resourceGroups.get(subscription, func() (resourceGroupsClient, error) {
		return newResourceGroupsClient(subscription, c.transport)
	})
	if err != nil {
		return nil, err
	}
	group, err := client.Get(ctx, name, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot get the resource group %s", name)
	}
	tags := make(map[string]string, len(group.Tags))
	for k, v := range group.Tags {
		tags[k] = ptr.Deref(v, "")
	}
	return tags, nil
}

func newResourceGroupsClient(subscription string, transport http.RoundTripper) (resourceGroupsClient, error) {
	options := azcore.ClientOptions{Retry: policy.RetryOptions{MaxRetries: -1}} // none
	if transport != nil {
		options.Transport = &http.Client{Transport: transport}
	}
	credential, err := azidentity.NewDefaultAzureCredential(&azidentity.DefaultAzureCredentialOptions{ClientOptions: options})
	if err != nil {
		return nil, errors.Wrap(err, "cannot find Azure credentials")
	}
	client, err := armresources.NewResourceGroupsClient(subscription, credential, &arm.ClientOptions{
		ClientOptions: options,
		// It would need the right to register, and a second request.
		DisableRPRegistration: true,
	})
	return client, errors.Wrap(err, "cannot configure the Azure client")
}
