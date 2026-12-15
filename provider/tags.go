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

import "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfbridge"

const tagsAllAttr = "tags_all"

// markTagsAllComputedOnly marks `tags_all` as output-only in the Pulumi schema for SDKv2
// resources. Upstream historically defined SDKv2 `tags_all` as Optional+Computed even though users
// should never configure it directly; upstream computes `tags_all` in its `setTagsAll` CustomizeDiff
// interceptor and (starting in v6.74.0) warns when `tags_all` is set in configuration.
//
// The caller is responsible for applying this only to SDKv2 resources that have non-computed
// `tags` and an optional/computed `tags_all` field. ProviderFromMeta enforces that with generated
// AWS resource metadata. Resources whose `tags_all` is already Computed-only upstream (Plugin
// Framework resources and SDKv2 resources using `TagsSchemaComputedOnly`) are excluded.
func markTagsAllComputedOnly(prov tfbridge.ProviderInfo, key string) {
	if prov.Resources[key].GetFields() == nil {
		prov.Resources[key].Fields = map[string]*tfbridge.SchemaInfo{}
	}
	fields := prov.Resources[key].GetFields()

	if _, ok := fields[tagsAllAttr]; !ok {
		fields[tagsAllAttr] = &tfbridge.SchemaInfo{}
	}

	fields[tagsAllAttr].MarkAsComputedOnly = tfbridge.True()
	fields[tagsAllAttr].MarkAsOptional = tfbridge.False()
}
