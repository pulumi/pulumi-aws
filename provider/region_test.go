// Copyright 2016-2026, Pulumi Corporation.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package provider

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pfbridge "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/pf/tfbridge"
	shim "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim"
	"github.com/pulumi/pulumi/pkg/v3/resource/plugin"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
)

func TestComputedOnlyRegionSkipsApplyRegion(t *testing.T) {
	setReplayAWSEnv(t)
	ctx := context.Background()
	p := Provider()

	// Invariant: every resource with a Computed-only region attribute must be excluded from
	// HasUsableRegion and must not inject region in PreCheckCallback.
	foundSavingsPlan := false
	p.P.ResourcesMap().Range(func(key string, res shim.Resource) bool {
		region, ok := res.Schema().GetOk("region")
		if !ok || !region.Computed() || region.Optional() || region.Required() {
			return true
		}
		if key == "aws_savingsplans_savings_plan" {
			foundSavingsPlan = true
		}
		assert.False(t, awsResourceMetadatas[key].HasUsableRegion,
			"resource %q has Computed-only region and must have HasUsableRegion=false", key)
		if resInfo := p.Resources[key]; resInfo != nil && resInfo.PreCheckCallback != nil {
			out, err := resInfo.PreCheckCallback(ctx, resource.PropertyMap{}, resource.PropertyMap{
				"region": resource.NewStringProperty("us-east-1"),
			})
			require.NoError(t, err, "%q", key)
			assert.NotContains(t, out, resource.PropertyKey("region"),
				"resource %q PreCheckCallback must not inject region", key)
		}
		return true
	})
	require.True(t, foundSavingsPlan,
		"expected aws_savingsplans_savings_plan to have Computed-only region")

	// Regression for pulumi/pulumi-aws#6834: Check and preview must succeed for
	// aws.savingsplans.SavingsPlan when the provider has a region configured.
	info := *Provider()
	srv, err := pfbridge.MakeMuxedServer(ctx, info.Name, info, []byte("{}"))(nil)
	require.NoError(t, err)

	chkCfg, err := srv.CheckConfig(ctx, &pulumirpc.CheckRequest{
		Urn:  "urn:pulumi:test::proj::pulumi:providers:aws::p",
		Olds: mustStruct(t, map[string]any{}),
		News: mustStruct(t, map[string]any{
			"accessKey":                 "test",
			"secretKey":                 "test",
			"region":                    "ca-central-1",
			"skipCredentialsValidation": "true",
			"skipMetadataApiCheck":      "true",
			"skipRegionValidation":      "true",
			"skipRequestingAccountId":   "true",
		}),
	})
	require.NoError(t, err)
	require.Empty(t, chkCfg.Failures)

	_, err = srv.Configure(ctx, &pulumirpc.ConfigureRequest{Args: chkCfg.Inputs})
	require.NoError(t, err)

	const spURN = "urn:pulumi:test::proj::aws:savingsplans/savingsPlan:SavingsPlan::sp"
	chkResp, err := srv.Check(ctx, &pulumirpc.CheckRequest{
		Urn:  spURN,
		Olds: mustStruct(t, map[string]any{}),
		News: mustStruct(t, map[string]any{
			"savingsPlanOfferingId": "00000000-0000-0000-0000-000000000000",
			"commitment":            "1.500",
			"purchaseTime":          "2027-01-01T05:00:00Z",
		}),
	})
	require.NoError(t, err)
	assert.Empty(t, chkResp.Failures, "Check should succeed without injecting region")
	assert.NotContains(t, chkResp.Inputs.AsMap(), "region",
		"Check inputs must not inject region for Computed-only region resource")

	previewResp, err := srv.Create(ctx, &pulumirpc.CreateRequest{
		Urn:        spURN,
		Properties: chkResp.Inputs,
		Preview:    true,
	})
	require.NoError(t, err)
	previewProps, err := plugin.UnmarshalProperties(previewResp.Properties, plugin.MarshalOptions{
		KeepUnknowns: true,
	})
	require.NoError(t, err)
	assert.True(t, previewProps["region"].IsComputed(),
		"region should be computed during preview, not copied from provider config (got %v)",
		previewProps["region"])
}
