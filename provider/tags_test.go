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
