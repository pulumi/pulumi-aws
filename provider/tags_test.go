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

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pfbridge "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/pf/tfbridge"
	shim "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
)

func TestStripTagsAllValidateDiagFunc(t *testing.T) {
	t.Parallel()

	up := newUpstreamProvider(context.Background()).SDKV2Provider

	snsTopic := up.ResourcesMap["aws_sns_topic"]
	require.NotNil(t, snsTopic)

	for name, cfg := range map[string]map[string]any{
		"non-empty tags_all": {tagsAllAttr: map[string]any{"k": "v"}},
		"empty tags_all":     {tagsAllAttr: map[string]any{}},
	} {
		diags := snsTopic.Validate(terraform.NewResourceConfigRaw(cfg))
		assert.Empty(t, diags, "expected zero diagnostics for %s", name)
	}

	for name, r := range up.ResourcesMap {
		if s, ok := r.SchemaMap()[tagsAllAttr]; ok && s != nil {
			assert.Nil(t, s.ValidateDiagFunc, "resource %s tags_all should not keep ValidateDiagFunc", name)
		}
	}

	countComputedWarnings := func(r *schema.Resource, cfg map[string]any) int {
		var warnings int
		for _, d := range r.Validate(terraform.NewResourceConfigRaw(cfg)) {
			if d.Severity == diag.Warning && d.Summary == "Argument is computed" {
				warnings++
			}
		}
		return warnings
	}

	// Ensure upstream's shared sync.OnceValue schema singleton was not mutated for data source tags.
	snsTopicDS := up.DataSourcesMap["aws_sns_topic"]
	require.NotNil(t, snsTopicDS)
	assert.Equal(t, 1, countComputedWarnings(snsTopicDS, map[string]any{
		"name": "n",
		"tags": map[string]any{"k": "v"},
	}))

	// Ensure non-tag WarnShouldBeComputedOnly validators remain active.
	kinesisStream := up.ResourcesMap["aws_kinesis_stream"]
	require.NotNil(t, kinesisStream)
	assert.Equal(t, 1, countComputedWarnings(kinesisStream, map[string]any{
		"name": "n",
		"arn":  "a",
	}))
}

func TestStripTagsAllValidateDiagFuncSupportsSchemaAndSchemaFunc(t *testing.T) {
	t.Parallel()

	sharedTagsSchema := &schema.Schema{
		Type:     schema.TypeMap,
		Optional: true,
		Computed: true,
		Elem:     &schema.Schema{Type: schema.TypeString},
		ValidateDiagFunc: validation.ToDiagFunc(func(any, string) ([]string, []error) {
			return []string{"Argument is computed"}, nil
		}),
	}

	schemaFuncCalls := 0
	p := &schema.Provider{
		ResourcesMap: map[string]*schema.Resource{
			"res_static": {
				Schema: map[string]*schema.Schema{
					tagsAllAttr: sharedTagsSchema,
				},
			},
			"res_lazy": {
				SchemaFunc: func() map[string]*schema.Schema {
					schemaFuncCalls++
					return map[string]*schema.Schema{
						tagsAllAttr: sharedTagsSchema,
					}
				},
			},
		},
		DataSourcesMap: map[string]*schema.Resource{
			"ds_tags": {
				Schema: map[string]*schema.Schema{
					"tags": sharedTagsSchema,
				},
			},
		},
	}

	stripTagsAllValidateDiagFunc(p)
	require.Equal(t, 0, schemaFuncCalls, "SchemaFunc should not be evaluated eagerly")

	staticTagsAll := p.ResourcesMap["res_static"].SchemaMap()[tagsAllAttr]
	require.NotNil(t, staticTagsAll)
	assert.Nil(t, staticTagsAll.ValidateDiagFunc)

	lazyTagsAll := p.ResourcesMap["res_lazy"].SchemaMap()[tagsAllAttr]
	require.NotNil(t, lazyTagsAll)
	assert.Nil(t, lazyTagsAll.ValidateDiagFunc)
	assert.Equal(t, 1, schemaFuncCalls)

	assert.NotNil(t, sharedTagsSchema.ValidateDiagFunc, "shared schema pointer must not be mutated")
	assert.NotNil(t, p.DataSourcesMap["ds_tags"].SchemaMap()["tags"].ValidateDiagFunc)
}

func TestComputedOnlyTagsAllSkipsApplyTags(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	p := Provider()
	up := newUpstreamProvider(ctx).SDKV2Provider

	// Invariant: every SDKv2 resource with Computed-only tags_all must be excluded from
	// HasTagsAndTagsAll and must not get applyTags / tags_all MarkAs* overrides.
	foundGlobalReplicationGroup := false
	p.P.ResourcesMap().Range(func(key string, res shim.Resource) bool {
		if _, isSDKV2 := up.ResourcesMap[key]; !isSDKV2 {
			return true
		}
		tagsAll, ok := res.Schema().GetOk(tagsAllAttr)
		if !ok || !tagsAll.Computed() || tagsAll.Optional() {
			return true
		}
		if key == "aws_elasticache_global_replication_group" {
			foundGlobalReplicationGroup = true
		}
		assert.False(t, awsResourceMetadatas[key].HasTagsAndTagsAll,
			"resource %q has Computed-only tags_all and must have HasTagsAndTagsAll=false", key)
		if resInfo := p.Resources[key]; resInfo != nil {
			if field := resInfo.GetFields()[tagsAllAttr]; field != nil {
				assert.Nil(t, field.MarkAsComputedOnly,
					"resource %q should not set MarkAsComputedOnly on already Computed-only tags_all", key)
				assert.Nil(t, field.MarkAsOptional,
					"resource %q should not set MarkAsOptional on already Computed-only tags_all", key)
			}
		}
		return true
	})
	require.True(t, foundGlobalReplicationGroup,
		"expected aws_elasticache_global_replication_group to have Computed-only tags_all")

	makeConfiguredServer := func(t *testing.T, defaultTags map[string]any) pulumirpc.ResourceProviderServer {
		t.Helper()
		info := *Provider()
		srv, err := pfbridge.MakeMuxedServer(ctx, info.Name, info, []byte("{}"))(nil)
		require.NoError(t, err)
		cfg := map[string]any{
			"accessKey":                 "test",
			"secretKey":                 "test",
			"region":                    "us-east-1",
			"skipCredentialsValidation": "true",
			"skipMetadataApiCheck":      "true",
			"skipRequestingAccountId":   "true",
		}
		if defaultTags != nil {
			cfg["defaultTags"] = map[string]any{"tags": defaultTags}
		}
		chkCfg, err := srv.CheckConfig(ctx, &pulumirpc.CheckRequest{
			Urn:  "urn:pulumi:test::proj::pulumi:providers:aws::p",
			Olds: mustStruct(t, map[string]any{}),
			News: mustStruct(t, cfg),
		})
		require.NoError(t, err)
		require.Empty(t, chkCfg.Failures)
		_, err = srv.Configure(ctx, &pulumirpc.ConfigureRequest{Args: chkCfg.Inputs})
		require.NoError(t, err)
		return srv
	}

	const grgURN = "urn:pulumi:test::proj::aws:elasticache/globalReplicationGroup:GlobalReplicationGroup::global"
	baseNews := func(tags map[string]any) map[string]any {
		m := map[string]any{
			"globalReplicationGroupIdSuffix": "example",
			"primaryReplicationGroupId":      "primary-rg",
		}
		if tags != nil {
			m["tags"] = tags
		}
		return m
	}

	// Regression for pulumi/pulumi-aws#6746: Check must succeed without injecting tagsAll
	// regardless of whether defaultTags or resource tags are configured.
	checkCases := []struct {
		name        string
		defaultTags map[string]any
		resTags     map[string]any
	}{
		{name: "defaultTags only", defaultTags: map[string]any{"env": "dev"}},
		{name: "no tags or defaultTags"},
		{name: "resource tags only", resTags: map[string]any{"k": "v"}},
		{
			name:        "defaultTags and resource tags",
			defaultTags: map[string]any{"env": "dev"},
			resTags:     map[string]any{"k": "v"},
		},
	}
	for _, tc := range checkCases {
		t.Run("check/"+tc.name, func(t *testing.T) {
			t.Parallel()
			srv := makeConfiguredServer(t, tc.defaultTags)
			resp, err := srv.Check(ctx, &pulumirpc.CheckRequest{
				Urn:  grgURN,
				Olds: mustStruct(t, map[string]any{}),
				News: mustStruct(t, baseNews(tc.resTags)),
			})
			require.NoError(t, err)
			assert.Empty(t, resp.Failures, "Check should not fail for %s", tc.name)
			assert.NotContains(t, resp.Inputs.AsMap(), "tagsAll",
				"Check inputs must not inject tagsAll for Computed-only tags_all resource")
		})
	}

	// Verify Diff still detects provider defaultTags updates without replacement.
	t.Run("diff/update defaultTags", func(t *testing.T) {
		t.Parallel()
		srvInitial := makeConfiguredServer(t, map[string]any{"env": "dev"})
		initialCheck, err := srvInitial.Check(ctx, &pulumirpc.CheckRequest{
			Urn:  grgURN,
			Olds: mustStruct(t, map[string]any{}),
			News: mustStruct(t, baseNews(nil)),
		})
		require.NoError(t, err)
		require.Empty(t, initialCheck.Failures)

		srvUpdated := makeConfiguredServer(t, map[string]any{"env": "prod"})
		updatedCheck, err := srvUpdated.Check(ctx, &pulumirpc.CheckRequest{
			Urn:  grgURN,
			Olds: initialCheck.Inputs,
			News: mustStruct(t, baseNews(nil)),
		})
		require.NoError(t, err)
		require.Empty(t, updatedCheck.Failures)

		diffResp, err := srvUpdated.Diff(ctx, &pulumirpc.DiffRequest{
			Id:        "grg-example",
			Urn:       grgURN,
			OldInputs: initialCheck.Inputs,
			Olds: mustStruct(t, map[string]any{
				"id":                             "grg-example",
				"globalReplicationGroupIdSuffix": "example",
				"primaryReplicationGroupId":      "primary-rg",
				"region":                         "us-east-1",
				"tagsAll":                        map[string]any{"env": "dev"},
			}),
			News: updatedCheck.Inputs,
		})
		require.NoError(t, err)
		assert.Equal(t, pulumirpc.DiffResponse_DIFF_SOME, diffResp.Changes)
		assert.Empty(t, diffResp.Replaces)
		assert.Contains(t, diffResp.Diffs, "tagsAll")
		for k := range diffResp.DetailedDiff {
			assert.NotEqual(t, "tagsAll", k, "output-only tagsAll should be filtered from DetailedDiff")
			assert.NotContains(t, k, "tagsAll.", "output-only tagsAll child %q should be filtered from DetailedDiff", k)
		}
	})
}
