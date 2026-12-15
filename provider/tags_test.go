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
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	pfbridge "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/pf/tfbridge"
	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfbridge"
	shim "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim"
	shimv2 "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim/sdk-v2"
	"github.com/pulumi/pulumi/pkg/v3/engine"
	"github.com/pulumi/pulumi/pkg/v3/resource/deploy"
	"github.com/pulumi/pulumi/pkg/v3/resource/plugin"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
)

func TestTagsAllSchemaComputedOnly(t *testing.T) {
	t.Parallel()

	p := Provider()

	sdkv2Resources := []string{
		"aws_s3_bucket",
		"aws_sqs_queue",
		"aws_appconfig_application",
		"aws_security_group",
	}
	for _, key := range sdkv2Resources {
		res, ok := p.Resources[key]
		require.True(t, ok, "missing SDKv2 resource %q", key)
		tagsAll := res.GetFields()[tagsAllAttr]
		require.NotNil(t, tagsAll, "expected tags_all SchemaInfo on %q", key)
		assertBoolPtr(t, tagsAll.MarkAsComputedOnly, true, "tags_all MarkAsComputedOnly on %q", key)
		assertBoolPtr(t, tagsAll.MarkAsOptional, false, "tags_all MarkAsOptional on %q", key)
	}

	// Plugin Framework resources already mark tags_all Computed-only upstream,
	// so markTagsAllComputedOnly should not add a tags_all SchemaInfo override.
	pfRes, ok := p.Resources["aws_appconfig_environment"]
	require.True(t, ok, "missing PF resource aws_appconfig_environment")
	assert.Nil(t, pfRes.GetFields()[tagsAllAttr], "PF resource should not need tags_all SchemaInfo override")
}

func TestComputedOnlyTagsAllSkipsMarkTagsAll(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	p := Provider()
	up := newUpstreamProvider(ctx).SDKV2Provider

	// Invariant: every SDKv2 resource with Computed-only tags_all must be excluded from
	// HasTagsAndTagsAll and must not get tags_all MarkAs* overrides.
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
				"globalNodeGroups":               []any{},
				"globalReplicationGroupIdSuffix": "example",
				"numNodeGroups":                  1,
				"primaryReplicationGroupId":      "primary-rg",
				"region":                         "us-east-1",
				"tagsAll":                        map[string]any{"env": "dev"},
			}),
			News: updatedCheck.Inputs,
		})
		require.NoError(t, err)
		assert.Equal(t, pulumirpc.DiffResponse_DIFF_SOME, diffResp.Changes)
		assert.Empty(t, diffResp.Replaces)
		assert.Equal(t, []string{"tagsAll"}, diffResp.Diffs)
		assert.True(t, diffResp.HasDetailedDiff)
		assert.Empty(t, diffResp.DetailedDiff, "output-only tagsAll should be filtered from DetailedDiff")
	})
}

func TestTagsValidateResourceNoWarnings(t *testing.T) {
	t.Parallel()

	p := Provider()
	ctx := context.Background()
	v2p := shimv2.NewProvider(newUpstreamProvider(ctx).SDKV2Provider)

	type resourceCase struct {
		tfName     string
		baseConfig resource.PropertyMap
	}
	resources := []resourceCase{
		{
			tfName: "aws_s3_bucket",
			baseConfig: resource.PropertyMap{
				"bucket": resource.NewStringProperty("test-bucket"),
			},
		},
		{
			tfName: "aws_sqs_queue",
			baseConfig: resource.PropertyMap{
				"name": resource.NewStringProperty("test-queue"),
			},
		},
		{
			tfName: "aws_appconfig_application",
			baseConfig: resource.PropertyMap{
				"name": resource.NewStringProperty("test-app"),
			},
		},
		{
			tfName: "aws_security_group",
			baseConfig: resource.PropertyMap{
				"name": resource.NewStringProperty("test-sg"),
			},
		},
	}

	type tagCase struct {
		name        string
		tags        map[string]string
		defaultTags map[string]string
		ignoreKeys  []string
	}
	tagCases := []tagCase{
		{
			name: "untagged",
		},
		{
			name: "resource-tags-only",
			tags: map[string]string{"env": "dev"},
		},
		{
			name:        "default-tags-only",
			defaultTags: map[string]string{"owner": "team"},
		},
		{
			name:        "resource-and-default-tags",
			tags:        map[string]string{"env": "dev", "owner": "override"},
			defaultTags: map[string]string{"owner": "team", "cost": "123"},
		},
		{
			name:        "ignore-tags-with-default-tags",
			defaultTags: map[string]string{"owner": "team", "ignored": "x"},
			ignoreKeys:  []string{"ignored"},
		},
	}

	for _, rc := range resources {
		resInfo := p.Resources[rc.tfName]
		require.NotNil(t, resInfo, "missing ResourceInfo for %q", rc.tfName)
		tfRes := p.P.ResourcesMap().Get(rc.tfName)
		require.NotNil(t, tfRes, "missing shim resource for %q", rc.tfName)

		for _, tc := range tagCases {
			t.Run(rc.tfName+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				cfg := rc.baseConfig.Copy()
				if tc.tags != nil {
					cfg["tags"] = stringMapPropertyValue(tc.tags)
				}

				meta := resource.PropertyMap{
					"region": resource.NewStringProperty("us-east-1"),
				}
				if tc.defaultTags != nil {
					meta["defaultTags"] = resource.NewObjectProperty(resource.PropertyMap{
						"tags": stringMapPropertyValue(tc.defaultTags),
					})
				}
				if len(tc.ignoreKeys) > 0 {
					vals := make([]resource.PropertyValue, len(tc.ignoreKeys))
					for i, k := range tc.ignoreKeys {
						vals[i] = resource.NewStringProperty(k)
					}
					meta["ignoreTags"] = resource.NewObjectProperty(resource.PropertyMap{
						"keys": resource.NewArrayProperty(vals),
					})
				}

				news := cfg
				if resInfo.PreCheckCallback != nil {
					var err error
					news, err = resInfo.PreCheckCallback(ctx, news, meta)
					require.NoError(t, err)
				}
				assert.NotContains(t, news, resource.PropertyKey("tagsAll"), "PreCheckCallback should not inject tagsAll for %s (%s)", rc.tfName, tc.name)

				tfInputs, _, err := tfbridge.MakeTerraformInputs(
					ctx,
					&tfbridge.PulumiResource{
						URN:        resource.URN("urn:pulumi:test::proj::" + string(resInfo.Tok) + "::res"),
						Properties: news,
					},
					meta,
					resource.PropertyMap{},
					news,
					tfRes.Schema(),
					resInfo.GetFields(),
				)
				require.NoError(t, err)
				assert.NotContains(t, tfInputs, tagsAllAttr, "MakeTerraformInputs should not populate tags_all for %s (%s)", rc.tfName, tc.name)

				tfConfig := tfbridge.MakeTerraformConfigFromInputs(ctx, v2p, tfInputs)
				warns, errs := v2p.ValidateResource(ctx, rc.tfName, tfConfig)
				assert.Empty(t, warns, "expected zero validation warnings for %s (%s)", rc.tfName, tc.name)
				assert.Empty(t, errs, "expected zero validation errors for %s (%s)", rc.tfName, tc.name)
			})
		}
	}
}

func TestTagsDiffMatrix(t *testing.T) {
	setReplayAWSEnv(t)

	type resourceSpec struct {
		name               string
		urn                string
		id                 string
		v7xHasTagsAllInput bool
		baseProps          map[string]any
		// extraStateProps are read-only/computed outputs required in prior state.
		extraStateProps map[string]any
	}
	resources := []resourceSpec{
		{
			name:               "sdkv2-s3-bucket",
			urn:                "urn:pulumi:test::tags-matrix::aws:s3/bucket:Bucket::testBucket",
			id:                 "test-bucket-1234567",
			v7xHasTagsAllInput: true,
			baseProps: map[string]any{
				"bucket": "test-bucket-1234567",
				"region": "us-east-1",
			},
			extraStateProps: map[string]any{
				"forceDestroy": false,
			},
		},
		{
			name:               "sdkv2-sqs-queue",
			urn:                "urn:pulumi:test::tags-matrix::aws:sqs/queue:Queue::testQueue",
			id:                 "https://sqs.us-east-1.amazonaws.com/123456789012/test-queue-1234567",
			v7xHasTagsAllInput: true,
			baseProps: map[string]any{
				"name":   "test-queue-1234567",
				"region": "us-east-1",
			},
			extraStateProps: map[string]any{
				"contentBasedDeduplication": false,
				"delaySeconds":              0,
				"fifoQueue":                 false,
				"maxMessageSize":            262144,
				"messageRetentionSeconds":   345600,
				"receiveWaitTimeSeconds":    0,
				"visibilityTimeoutSeconds":  30,
			},
		},
		{
			name: "pf-appconfig-environment",
			urn:  "urn:pulumi:test::tags-matrix::aws:appconfig/environment:Environment::testEnv",
			id:   "env1234:app1234",
			baseProps: map[string]any{
				"applicationId": "app1234",
				"name":          "test-env",
				"region":        "us-east-1",
			},
			extraStateProps: map[string]any{
				"environmentId": "env1234",
				"arn":           "arn:aws:appconfig:us-east-1:123456789012:application/app1234/environment/env1234",
				"description":   "",
				"monitors":      []any{},
				"state":         "READY_FOR_DEPLOYMENT",
			},
		},
	}

	type diffCase struct {
		name           string
		oldDefaultTags map[string]string
		oldTags        map[string]string
		newDefaultTags map[string]string
		newTags        map[string]string
		wantChanges    pulumirpc.DiffResponse_DiffChanges
	}
	cases := []diffCase{
		{
			name:        "untagged-noop",
			wantChanges: pulumirpc.DiffResponse_DIFF_NONE,
		},
		{
			name:           "default-tags-only-noop",
			oldDefaultTags: map[string]string{"env": "prod"},
			newDefaultTags: map[string]string{"env": "prod"},
			wantChanges:    pulumirpc.DiffResponse_DIFF_NONE,
		},
		{
			name:           "default-and-resource-tags-with-shadowing-noop",
			oldDefaultTags: map[string]string{"env": "prod", "owner": "platform"},
			oldTags:        map[string]string{"env": "override", "app": "web"},
			newDefaultTags: map[string]string{"env": "prod", "owner": "platform"},
			newTags:        map[string]string{"env": "override", "app": "web"},
			wantChanges:    pulumirpc.DiffResponse_DIFF_NONE,
		},
		{
			name:           "add-default-tags",
			newDefaultTags: map[string]string{"env": "prod"},
			wantChanges:    pulumirpc.DiffResponse_DIFF_SOME,
		},
		{
			name:           "update-default-tags-value",
			oldDefaultTags: map[string]string{"env": "prod"},
			newDefaultTags: map[string]string{"env": "staging"},
			wantChanges:    pulumirpc.DiffResponse_DIFF_SOME,
		},
		{
			name:           "add-second-default-tag",
			oldDefaultTags: map[string]string{"env": "prod"},
			newDefaultTags: map[string]string{"env": "prod", "team": "core"},
			wantChanges:    pulumirpc.DiffResponse_DIFF_SOME,
		},
		{
			name:           "remove-one-of-two-default-tags",
			oldDefaultTags: map[string]string{"env": "prod", "team": "core"},
			newDefaultTags: map[string]string{"team": "core"},
			wantChanges:    pulumirpc.DiffResponse_DIFF_SOME,
		},
		{
			name:           "remove-all-default-tags-without-resource-tags",
			oldDefaultTags: map[string]string{"env": "prod"},
			wantChanges:    pulumirpc.DiffResponse_DIFF_SOME,
		},
		{
			name:           "remove-all-default-tags-keeping-resource-tags",
			oldDefaultTags: map[string]string{"env": "prod"},
			oldTags:        map[string]string{"app": "web"},
			newTags:        map[string]string{"app": "web"},
			wantChanges:    pulumirpc.DiffResponse_DIFF_SOME,
		},
		{
			name:           "drop-resource-tags-keeping-default-tags",
			oldDefaultTags: map[string]string{"env": "prod"},
			oldTags:        map[string]string{"app": "web"},
			newDefaultTags: map[string]string{"env": "prod"},
			wantChanges:    pulumirpc.DiffResponse_DIFF_SOME,
		},
		{
			name:           "update-default-tag-to-empty-string",
			oldDefaultTags: map[string]string{"env": "prod"},
			newDefaultTags: map[string]string{"env": ""},
			wantChanges:    pulumirpc.DiffResponse_DIFF_SOME,
		},
		{
			name:           "remove-all-empty-string-default-tags",
			oldDefaultTags: map[string]string{"env": ""},
			wantChanges:    pulumirpc.DiffResponse_DIFF_SOME,
		},
		{
			name:           "change-resource-tag-with-default-tags",
			oldDefaultTags: map[string]string{"env": "prod"},
			oldTags:        map[string]string{"app": "web"},
			newDefaultTags: map[string]string{"env": "prod"},
			newTags:        map[string]string{"app": "api"},
			wantChanges:    pulumirpc.DiffResponse_DIFF_SOME,
		},
	}

	stateShapes := []struct {
		name               string
		tagsAllInOldInputs bool
	}{
		{name: "v7x-state-with-tagsAll-input", tagsAllInOldInputs: true},
		{name: "new-state-without-tagsAll-input", tagsAllInOldInputs: false},
	}

	ctx := context.Background()

	for _, rs := range resources {
		for _, shape := range stateShapes {
			if shape.tagsAllInOldInputs && !rs.v7xHasTagsAllInput {
				continue
			}
			for _, tc := range cases {
				t.Run(rs.name+"/"+shape.name+"/"+tc.name, func(t *testing.T) {
					server := configureTestTagProvider(t, ctx, tc.newDefaultTags)

					oldTagsAll := mergeStringMaps(tc.oldDefaultTags, tc.oldTags)

					oldInputs := maps.Clone(rs.baseProps)
					if tc.oldTags != nil {
						oldInputs["tags"] = toAnyMap(tc.oldTags)
					}
					if shape.tagsAllInOldInputs {
						oldInputs["tagsAll"] = toAnyMap(oldTagsAll)
					}

					olds := maps.Clone(rs.baseProps)
					olds["id"] = rs.id
					for k, v := range rs.extraStateProps {
						olds[k] = v
					}
					if tc.oldTags != nil {
						olds["tags"] = toAnyMap(tc.oldTags)
					}
					olds["tagsAll"] = toAnyMap(oldTagsAll)

					rawNews := maps.Clone(rs.baseProps)
					if tc.newTags != nil {
						rawNews["tags"] = toAnyMap(tc.newTags)
					}

					checkResp, err := server.Check(ctx, &pulumirpc.CheckRequest{
						Urn:  rs.urn,
						Olds: mustStruct(t, oldInputs),
						News: mustStruct(t, rawNews),
					})
					require.NoError(t, err)
					require.Empty(t, checkResp.Failures, "unexpected Check failures")
					_, hasTagsAllInput := checkResp.Inputs.GetFields()["tagsAll"]
					assert.False(t, hasTagsAllInput, "Check should not inject tagsAll into inputs")

					diffResp, err := server.Diff(ctx, &pulumirpc.DiffRequest{
						Id:        rs.id,
						Urn:       rs.urn,
						Olds:      mustStruct(t, olds),
						OldInputs: mustStruct(t, oldInputs),
						News:      checkResp.Inputs,
					})
					require.NoError(t, err)
					assert.Empty(t, diffResp.Replaces, "tag transition should not force replacement")
					assert.Equal(t, tc.wantChanges, diffResp.Changes,
						"unexpected diff changes (detailedDiff=%v)", diffResp.DetailedDiff)

					if tc.wantChanges == pulumirpc.DiffResponse_DIFF_SOME && diffResp.Changes == pulumirpc.DiffResponse_DIFF_SOME {
						newTagsAll := mergeStringMaps(tc.newDefaultTags, tc.newTags)
						displayed := computeDisplayedUpdateDiff(t, rs.urn, oldInputs, olds, checkResp.Inputs, diffResp)
						assertDisplayedTagDiffValid(t, displayed, tc.oldTags, tc.newTags, oldTagsAll, newTagsAll)
					}
				})
			}
		}
	}
}

func TestTagsDiffUnknownResourceTags(t *testing.T) {
	setReplayAWSEnv(t)
	ctx := context.Background()

	const unknownSentinel = "04da6b54-80e4-46f7-96ec-b56ff0331ba9"

	server := configureTestTagProvider(t, ctx, map[string]string{"env": "prod"})

	oldInputs := map[string]any{
		"bucket": "test-bucket-unknown",
		"region": "us-east-1",
		"tags":   map[string]any{"app": "web"},
	}
	olds := map[string]any{
		"id":      "test-bucket-unknown",
		"bucket":  "test-bucket-unknown",
		"region":  "us-east-1",
		"tags":    map[string]any{"app": "web"},
		"tagsAll": map[string]any{"env": "prod", "app": "web"},
	}
	rawNews := map[string]any{
		"bucket": "test-bucket-unknown",
		"region": "us-east-1",
		"tags":   unknownSentinel,
	}

	checkResp, err := server.Check(ctx, &pulumirpc.CheckRequest{
		Urn:  "urn:pulumi:test::tags-unknown::aws:s3/bucket:Bucket::testBucket",
		Olds: mustStruct(t, oldInputs),
		News: mustStruct(t, rawNews),
	})
	require.NoError(t, err)
	require.Empty(t, checkResp.Failures)

	diffResp, err := server.Diff(ctx, &pulumirpc.DiffRequest{
		Id:        "test-bucket-unknown",
		Urn:       "urn:pulumi:test::tags-unknown::aws:s3/bucket:Bucket::testBucket",
		Olds:      mustStruct(t, olds),
		OldInputs: mustStruct(t, oldInputs),
		News:      checkResp.Inputs,
	})
	require.NoError(t, err)
	assert.Empty(t, diffResp.Replaces)
	assert.Equal(t, pulumirpc.DiffResponse_DIFF_SOME, diffResp.Changes)
}

func configureTestTagProvider(
	t *testing.T,
	ctx context.Context,
	defaultTags map[string]string,
) pulumirpc.ResourceProviderServer {
	t.Helper()

	server, err := testProviderServer()
	require.NoError(t, err)

	cfgNews := map[string]any{
		"accessKey":                 "test",
		"region":                    "us-east-1",
		"secretKey":                 "test",
		"skipCredentialsValidation": "true",
		"skipMetadataApiCheck":      "true",
		"skipRegionValidation":      "true",
		"skipRequestingAccountId":   "true",
		"version":                   "7.0.0",
	}
	if len(defaultTags) > 0 {
		cfgNews["defaultTags"] = map[string]any{
			"tags": toAnyMap(defaultTags),
		}
	}

	checkCfgResp, err := server.CheckConfig(ctx, &pulumirpc.CheckRequest{
		Urn:  "urn:pulumi:test::tags-matrix::pulumi:providers:aws::default",
		Olds: mustStruct(t, map[string]any{}),
		News: mustStruct(t, cfgNews),
	})
	require.NoError(t, err)
	require.Empty(t, checkCfgResp.Failures)

	_, err = server.Configure(ctx, &pulumirpc.ConfigureRequest{
		Args:            checkCfgResp.Inputs,
		AcceptSecrets:   true,
		AcceptResources: true,
		SendsOldInputs:  true,
	})
	require.NoError(t, err)

	return server
}

func stringMapPropertyValue(m map[string]string) resource.PropertyValue {
	pm := make(resource.PropertyMap, len(m))
	for k, v := range m {
		pm[resource.PropertyKey(k)] = resource.NewStringProperty(v)
	}
	return resource.NewObjectProperty(pm)
}

func mergeStringMaps(base, override map[string]string) map[string]string {
	merged := make(map[string]string, len(base)+len(override))
	maps.Copy(merged, base)
	maps.Copy(merged, override)
	return merged
}

func toAnyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// computeDisplayedUpdateDiff computes the exact structured ObjectDiff that
// `pulumi preview --diff` renders for an update step (matching
// pkg/backend/display/diff.go:renderDiff).
func computeDisplayedUpdateDiff(
	t *testing.T,
	urn string,
	oldInputs map[string]any,
	oldOutputs map[string]any,
	newInputs *structpb.Struct,
	diffResp *pulumirpc.DiffResponse,
) *property.ObjectDiff {
	t.Helper()

	newInputProps, err := plugin.UnmarshalProperties(newInputs, plugin.MarshalOptions{
		KeepUnknowns: true,
		KeepSecrets:  true,
	})
	require.NoError(t, err)

	var detailedDiff map[string]plugin.PropertyDiff
	if diffResp.HasDetailedDiff {
		detailedDiff = make(map[string]plugin.PropertyDiff, len(diffResp.DetailedDiff))
		for k, v := range diffResp.DetailedDiff {
			detailedDiff[k] = plugin.PropertyDiff{
				Kind:      rpcDiffKindToPlugin(v.GetKind()),
				InputDiff: v.GetInputDiff(),
			}
		}
	}

	step := engine.StepEventMetadata{
		Op:  deploy.OpUpdate,
		URN: resource.URN(urn),
		Old: &engine.StepEventStateMetadata{
			Inputs:  resource.FromResourcePropertyMap(resource.NewPropertyMapFromMap(oldInputs)),
			Outputs: resource.FromResourcePropertyMap(resource.NewPropertyMapFromMap(oldOutputs)),
		},
		New: &engine.StepEventStateMetadata{
			Inputs: resource.FromResourcePropertyMap(newInputProps),
		},
		DetailedDiff: detailedDiff,
	}

	if step.DetailedDiff != nil {
		diff, _ := engine.TranslateDetailedDiff(&step, false /* refresh */)
		return diff
	}
	return step.Old.Inputs.Diff(step.New.Inputs)
}

func rpcDiffKindToPlugin(k pulumirpc.PropertyDiff_Kind) plugin.DiffKind {
	switch k {
	case pulumirpc.PropertyDiff_ADD:
		return plugin.DiffAdd
	case pulumirpc.PropertyDiff_ADD_REPLACE:
		return plugin.DiffAddReplace
	case pulumirpc.PropertyDiff_DELETE:
		return plugin.DiffDelete
	case pulumirpc.PropertyDiff_DELETE_REPLACE:
		return plugin.DiffDeleteReplace
	case pulumirpc.PropertyDiff_UPDATE:
		return plugin.DiffUpdate
	case pulumirpc.PropertyDiff_UPDATE_REPLACE:
		return plugin.DiffUpdateReplace
	default:
		return plugin.DiffUpdate
	}
}

// assertDisplayedTagDiffValid verifies that the user-facing ObjectDiff rendered
// by `pulumi preview --diff` does not misrepresent tag changes (for example,
// showing `- tagsAll: { ... }` deleting kept tags when only a defaultTag
// changed or was added).
func assertDisplayedTagDiffValid(
	t *testing.T,
	diff *property.ObjectDiff,
	oldTags, newTags, oldTagsAll, newTagsAll map[string]string,
) {
	t.Helper()

	if diff == nil {
		return
	}

	if deletedTagsAll, hasDel := diff.Deletes["tagsAll"]; hasDel {
		assert.Emptyf(t, newTagsAll,
			"displayed diff shows full `- tagsAll` deletion (%v), but expected tagsAll is non-empty (%v)",
			deletedTagsAll, newTagsAll)
		if deletedTagsAll.IsMap() {
			for key, v := range deletedTagsAll.AsMap().All() {
				oldVal, existed := oldTagsAll[key]
				assert.Truef(t, existed, "displayed `- tagsAll` deletes key %q that was not in oldTagsAll", key)
				if existed && v.IsString() {
					assert.Equalf(t, oldVal, v.AsString(), "displayed `- tagsAll.%s` had unexpected value", key)
				}
			}
		}
	}

	if addedTagsAll, hasAdd := diff.Adds["tagsAll"]; hasAdd {
		assert.Emptyf(t, oldTagsAll,
			"displayed diff shows full `+ tagsAll` addition (%v), but oldTagsAll was non-empty (%v)",
			addedTagsAll, oldTagsAll)
	}

	if updatedTagsAll, hasUpd := diff.Updates["tagsAll"]; hasUpd {
		if updatedTagsAll.Object != nil {
			for key, v := range updatedTagsAll.Object.Adds {
				wantVal, ok := newTagsAll[key]
				assert.Truef(t, ok, "displayed `~ tagsAll` adds unexpected key %q", key)
				_, wasOld := oldTagsAll[key]
				assert.Falsef(t, wasOld, "displayed `~ tagsAll` marks existing key %q as added", key)
				if ok && v.IsString() {
					assert.Equalf(t, wantVal, v.AsString(), "displayed `+ tagsAll.%s` mismatch", key)
				}
			}
			for key, v := range updatedTagsAll.Object.Deletes {
				oldVal, wasOld := oldTagsAll[key]
				assert.Truef(t, wasOld, "displayed `~ tagsAll` deletes key %q not in oldTagsAll", key)
				_, stillNew := newTagsAll[key]
				assert.Falsef(t, stillNew, "displayed `~ tagsAll` deletes key %q that is still present in newTagsAll", key)
				if wasOld && v.IsString() {
					assert.Equalf(t, oldVal, v.AsString(), "displayed `- tagsAll.%s` mismatch", key)
				}
			}
			for key, vd := range updatedTagsAll.Object.Updates {
				oldVal, wasOld := oldTagsAll[key]
				newVal, stillNew := newTagsAll[key]
				assert.Truef(t, wasOld && stillNew, "displayed `~ tagsAll.%s` update must exist in both old and new", key)
				if wasOld && vd.Old.IsString() {
					assert.Equalf(t, oldVal, vd.Old.AsString(), "displayed `~ tagsAll.%s` old value mismatch", key)
				}
				if stillNew && vd.New.IsString() {
					assert.Equalf(t, newVal, vd.New.AsString(), "displayed `~ tagsAll.%s` new value mismatch", key)
				}
			}
		} else if len(newTagsAll) > 0 {
			assert.Falsef(t, updatedTagsAll.New.IsNull(),
				"displayed `~ tagsAll` has null new value when newTagsAll is non-empty (%v)", newTagsAll)
		}
	}

	if deletedTags, hasDel := diff.Deletes["tags"]; hasDel {
		assert.Emptyf(t, newTags,
			"displayed diff shows full `- tags` deletion (%v), but expected resource tags is non-empty (%v)",
			deletedTags, newTags)
	}
}
