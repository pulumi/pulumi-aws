package provider

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"testing"

	awsnames "github.com/hashicorp/terraform-provider-aws/names/data"
	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfbridge"
	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfbridge/info"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	shim "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfshim"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
)

func TestExplicitTokenMappingsAreNecessary(t *testing.T) {
	t.Parallel()

	p := Provider()
	strategy := awsTokenStrategy(p)
	var redundant []string

	for terraformToken, override := range resourceOverrides(p.P) {
		// This helper owns the complete ResourceInfo, including its token.
		if terraformToken == "aws_batch_compute_environment" {
			continue
		}
		if _, ok := p.P.ResourcesMap().GetOk(terraformToken); !ok {
			t.Errorf("resource token override does not exist upstream: %s", terraformToken)
			continue
		}
		if override.Tok == "" {
			continue
		}
		candidate := *override
		candidate.Tok = ""
		if err := strategy.Resource(terraformToken, &candidate); err == nil && candidate.Tok == override.Tok {
			redundant = append(redundant, "resource "+terraformToken)
		}
	}
	for terraformToken, override := range dataSourceOverrides() {
		if _, ok := p.P.DataSourcesMap().GetOk(terraformToken); !ok {
			t.Errorf("data source token override does not exist upstream: %s", terraformToken)
			continue
		}
		if override.Tok == "" {
			continue
		}
		candidate := *override
		candidate.Tok = ""
		if err := strategy.DataSource(terraformToken, &candidate); err == nil && candidate.Tok == override.Tok {
			redundant = append(redundant, "data source "+terraformToken)
		}
	}

	sort.Strings(redundant)
	for _, terraformToken := range redundant {
		t.Errorf("redundant explicit token mapping: %s", terraformToken)
	}
}

func TestUpstreamModuleMap(t *testing.T) {
	t.Parallel()

	modules, err := upstreamModuleMap()
	require.NoError(t, err)

	assert.Equal(t, "AccountAccess", modules["accountaccess"])
	assert.Equal(t, "LambdaMicroVMs", modules["lambdamicrovms"])
	assert.Equal(t, ampMod, modules["prometheus"], "Pulumi compatibility overrides take precedence")
	assert.Equal(t, "SSO", modules["sso"], "not-implemented endpoint-only services are included")

	services, err := awsnames.ReadAllServiceData()
	require.NoError(t, err)
	upstreamPrefixes := map[string]struct{}{}
	for _, service := range services {
		prefix := upstreamResourcePrefix(service)
		if prefix != "" {
			upstreamPrefixes[prefix] = struct{}{}
		}
	}
	for prefix := range upstreamModuleExclusions {
		assert.Contains(t, upstreamPrefixes, prefix, "exclusion must match an upstream service prefix")
		assert.NotContains(t, modules, prefix, "excluded upstream prefix")
	}

	for _, service := range services {
		if service.ProviderPackage() == "ec2" {
			assert.Equal(t, "ec2", upstreamResourcePrefix(service), "regex prefix uses its canonical form")
			return
		}
	}
	t.Fatal("EC2 service metadata not found")
}

func TestAutomaticTokenMappings(t *testing.T) {
	t.Parallel()

	p := Provider()

	resourceTokens := map[string]string{
		"aws_auditmanager_assessment": "aws:auditmanager/assessment:Assessment",
		"aws_quicksight_namespace":    "aws:quicksight/namespace:Namespace",
		"aws_resourceexplorer2_index": "aws:resourceexplorer/index:Index",
	}
	for terraformToken, expected := range resourceTokens {
		actual, ok := p.Resources[terraformToken]
		require.True(t, ok, terraformToken)
		assert.Equal(t, expected, actual.Tok.String(), terraformToken)
	}

	actual, ok := p.DataSources["aws_cloudfront_distribution"]
	require.True(t, ok)
	assert.Equal(t, "aws:cloudfront/getDistribution:getDistribution", actual.Tok.String())

	function, ok := p.Functions["arn_build"]
	require.True(t, ok)
	assert.Equal(t, "aws:index/arnBuild:arnBuild", function.Tok.String())
}

// TestECRCredentialsHasInlineDocs ensures the aws_ecr_credentials shim data source, which has no
// upstream documentation of its own, ships inline docs instead of an empty/missing docs page.
// See https://github.com/pulumi/pulumi-aws/issues/1817.
func TestECRCredentialsHasInlineDocs(t *testing.T) {
	t.Parallel()

	p := Provider()

	ds, ok := p.DataSources["aws_ecr_credentials"]
	require.True(t, ok, "aws_ecr_credentials data source should be registered")
	require.NotNil(t, ds.Docs, "aws_ecr_credentials should have docs configured")
	assert.NotEmpty(t, ds.Docs.Markdown, "aws_ecr_credentials should provide inline markdown docs")
	assert.False(t, ds.Docs.AllowMissing,
		"aws_ecr_credentials should no longer rely on AllowMissing now that inline docs exist")
	assert.Contains(t, string(ds.Docs.Markdown), "registry_id",
		"docs should describe the registry_id argument")
}

func Test_parseAssumeRoles(t *testing.T) {
	t.Parallel()

	t.Run("parses correctly", func(t *testing.T) {
		vars := resource.PropertyMap{
			"assumeRoles": resource.NewArrayProperty([]resource.PropertyValue{
				resource.NewObjectProperty(resource.PropertyMap{
					"roleArn": resource.NewStringProperty("arn:aws:iam::12345678912:root"),
				}),
			}),
		}

		res, err := parseAssumeRoles(vars)
		assert.NoError(t, err)
		assert.Equal(t, 1, len(res))
		assert.Equal(t, "arn:aws:iam::12345678912:root", res[0].RoleARN)
	})

	t.Run("handles incorrect type", func(t *testing.T) {
		vars := resource.PropertyMap{
			"assumeRoles": resource.NewObjectProperty(resource.PropertyMap{
				"roleArn": resource.NewStringProperty("arn:aws:iam::12345678912:root"),
			}),
		}

		_, err := parseAssumeRoles(vars)
		assert.ErrorContains(t, err, "expected aws:assumeRoles to be an array, got object")
	})

	t.Run("rejects legacy singular config key", func(t *testing.T) {
		vars := resource.PropertyMap{
			"assumeRole": resource.NewObjectProperty(resource.PropertyMap{
				"roleArn": resource.NewStringProperty("arn:aws:iam::12345678912:root"),
			}),
		}

		_, err := parseAssumeRoles(vars)
		assert.ErrorContains(t, err, "invalid config key 'aws:assumeRole', should be 'aws:assumeRoles'")
	})
}

func TestParseDuration(t *testing.T) {
	t.Parallel()

	for _, v := range []string{
		"1",
		"60",
		"3600",
		"86400",
		"1s",
		"60s",
		"3600s",
	} {
		valid := resource.PropertyMap{
			"durationSeconds": resource.NewStringProperty(v),
		}
		d, err := durationFromConfig(valid, "durationSeconds")
		assert.NoError(t, err)
		assert.NotNil(t, d)
	}
}

func TestHasNonComputedTagsAndTagsAllOptimized(t *testing.T) {
	t.Parallel()

	p := Provider()
	p.P.ResourcesMap().Range(func(key string, value shim.Resource) bool {
		actual := awsResourceMetadatas[key].HasTagsAndTagsAll
		expected := hasNonComputedTagsAndTagsAll(key, value)
		assert.Equal(t, expected, actual, "%q", key)
		return true
	})
}

func TestHasOptionalOrRequiredNamePropertyOptimized(t *testing.T) {
	t.Parallel()

	p := Provider()
	p.P.ResourcesMap().Range(func(key string, _ shim.Resource) bool {
		actual := hasOptionalOrRequiredNameProperty(p.P, key)
		expected := awsResourceMetadatas[key].HasInputName
		assert.Equal(t, expected, actual, "%q", key)
		return true
	})
}

func TestHasUsableRegionMetadata(t *testing.T) {
	t.Parallel()

	p := Provider()
	p.P.ResourcesMap().Range(func(key string, value shim.Resource) bool {
		region, ok := value.Schema().GetOk("region")
		expected := ok && region.Deprecated() == "" && (region.Optional() || region.Required())
		actual := awsResourceMetadatas[key].HasUsableRegion
		assert.Equal(t, expected, actual, "%q", key)
		return true
	})
}

func TestRegionPreCheckCallbackInstalledFromMetadata(t *testing.T) {
	t.Parallel()

	p := Provider()
	key := findProviderResource(t, p, "resource with usable region", func(key string) bool {
		return awsResourceMetadatas[key].HasUsableRegion
	})

	callback := p.Resources[key].PreCheckCallback
	assert.NotNil(t, callback, "%q", key)

	config := resource.PropertyMap{
		"region": resource.NewStringProperty("us-east-1"),
	}
	meta := resource.PropertyMap{
		"region": resource.NewStringProperty("us-west-2"),
	}
	actual, err := callback(context.Background(), config, meta)
	assert.NoError(t, err, "%q", key)
	assert.Equal(t, "us-east-1", actual["region"].StringValue(), "%q", key)
}

func TestTagsAllComputedOnlyAppliesOnlyToSDKV2Resources(t *testing.T) {
	t.Parallel()

	p := Provider()
	upstreamProvider := newUpstreamProvider(context.Background())

	// Pin deterministic regional resources with tags/tags_all so PreCheckCallback
	// is always exercised instead of depending on map iteration order.
	const sdkv2Key = "aws_s3_bucket"
	_, isSDKV2 := upstreamProvider.SDKV2Provider.ResourcesMap[sdkv2Key]
	require.True(t, isSDKV2, "%q should be an SDKv2 resource", sdkv2Key)
	require.True(t, awsResourceMetadatas[sdkv2Key].HasTagsAndTagsAll, "%q should have tags and tags_all", sdkv2Key)
	sdkv2Res := p.Resources[sdkv2Key]
	require.NotNil(t, sdkv2Res)

	tagsAllField := sdkv2Res.GetFields()["tags_all"]
	require.NotNil(t, tagsAllField, "%q", sdkv2Key)
	assertBoolPtr(t, tagsAllField.MarkAsComputedOnly, true, "%q", sdkv2Key)
	assertBoolPtr(t, tagsAllField.MarkAsOptional, false, "%q", sdkv2Key)

	config := resource.PropertyMap{
		"tags": resource.NewObjectProperty(resource.PropertyMap{
			"explicit": resource.NewStringProperty("from-resource"),
			"shared":   resource.NewStringProperty("from-resource"),
		}),
	}
	meta := resource.PropertyMap{
		"defaultTags": resource.NewObjectProperty(resource.PropertyMap{
			"tags": resource.NewObjectProperty(resource.PropertyMap{
				"default": resource.NewStringProperty("from-default"),
				"shared":  resource.NewStringProperty("from-default"),
			}),
		}),
	}
	require.NotNil(t, sdkv2Res.PreCheckCallback, "%q should have a PreCheckCallback", sdkv2Key)
	actual, err := sdkv2Res.PreCheckCallback(context.Background(), config, meta)
	require.NoError(t, err, "%q", sdkv2Key)
	assert.NotContains(t, actual, resource.PropertyKey("tagsAll"), "%q should not inject tagsAll in PreCheckCallback", sdkv2Key)

	const pfKey = "aws_appconfig_environment"
	_, pfIsSDKV2 := upstreamProvider.SDKV2Provider.ResourcesMap[pfKey]
	require.False(t, pfIsSDKV2, "%q should be a Plugin Framework resource", pfKey)
	pfSchemaRes := p.P.ResourcesMap().Get(pfKey)
	require.NotNil(t, pfSchemaRes, "%q", pfKey)
	_, hasTags := pfSchemaRes.Schema().GetOk("tags")
	_, hasTagsAll := pfSchemaRes.Schema().GetOk("tags_all")
	assert.True(t, hasTags && hasTagsAll, "%q should have tags and tags_all", pfKey)
	assert.False(t, awsResourceMetadatas[pfKey].HasTagsAndTagsAll, "%q", pfKey)
	pfRes := p.Resources[pfKey]
	require.NotNil(t, pfRes, "%q", pfKey)
	assert.Nil(t, pfRes.GetFields()["tags_all"], "%q should not have a tags_all SchemaInfo override", pfKey)

	require.NotNil(t, pfRes.PreCheckCallback, "%q should have a PreCheckCallback", pfKey)
	actual, err = pfRes.PreCheckCallback(context.Background(), config, meta)
	require.NoError(t, err, "%q", pfKey)
	assert.NotContains(t, actual, resource.PropertyKey("tagsAll"), "%q should not inject tagsAll in PreCheckCallback", pfKey)
}

func TestSetAutonamingAddsGenericNameWithoutOverwritingFields(t *testing.T) {
	t.Parallel()

	explicitNameField := &tfbridge.SchemaInfo{}
	p := &tfbridge.ProviderInfo{
		Resources: map[string]*tfbridge.ResourceInfo{
			"aws_needs_name": {},
			"aws_has_name": {
				Fields: map[string]*tfbridge.SchemaInfo{
					nameProperty: explicitNameField,
				},
			},
			"aws_no_name": {},
		},
	}

	setAutonaming(p, func(_ shim.Provider, key string, _ shim.Resource) awsResourceMetadata {
		return awsResourceMetadata{HasInputName: key != "aws_no_name"}
	})

	assert.NotNil(t, p.Resources["aws_needs_name"].Fields[nameProperty].Default)
	assert.Same(t, explicitNameField, p.Resources["aws_has_name"].Fields[nameProperty])
	assert.Nil(t, p.Resources["aws_no_name"].Fields)
}

func findProviderResource(
	t *testing.T,
	p *tfbridge.ProviderInfo,
	description string,
	predicate func(string) bool,
) string {
	t.Helper()

	for key := range p.Resources {
		if predicate(key) {
			return key
		}
	}
	t.Fatalf("could not find %s", description)
	return ""
}

func assertBoolPtr(t *testing.T, actual *bool, expected bool, msgAndArgs ...any) {
	t.Helper()

	if assert.NotNil(t, actual, msgAndArgs...) {
		assert.Equal(t, expected, *actual, msgAndArgs...)
	}
}

func TestCustomAutoNameTransforms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		resource   string
		properties resource.PropertyMap
		urnName    string
		prefix     string
		suffix     string
	}{
		{
			name:     "SQS FIFO queue name ends with fifo suffix",
			resource: "aws_sqs_queue",
			properties: resource.PropertyMap{
				"fifoQueue": resource.NewBoolProperty(true),
			},
			urnName: "queue",
			prefix:  "queue-",
			suffix:  ".fifo",
		},
		{
			name:     "SQS standard queue name omits fifo suffix",
			resource: "aws_sqs_queue",
			properties: resource.PropertyMap{
				"fifoQueue": resource.NewBoolProperty(false),
			},
			urnName: "queue",
			prefix:  "queue-",
		},
		{
			name:     "KMS alias name has required alias prefix",
			resource: "aws_kms_alias",
			urnName:  "key",
			prefix:   "alias/key-",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			field := Provider().Resources[tt.resource].Fields["name"]
			actual, err := field.Default.ComputeDefault(context.Background(), tfbridge.ComputeDefaultOptions{
				URN:        resource.NewURN("stack", "project", "", "aws:index/resource:Resource", tt.urnName),
				Properties: tt.properties,
				Seed:       []byte("test-seed"),
			})
			assert.NoError(t, err)

			name, ok := actual.(string)
			assert.True(t, ok)
			assert.Truef(t, strings.HasPrefix(name, tt.prefix), "expected %q to have prefix %q", name, tt.prefix)
			if tt.suffix != "" {
				assert.Truef(t, strings.HasSuffix(name, tt.suffix), "expected %q to have suffix %q", name, tt.suffix)
			} else {
				assert.Falsef(t, strings.HasSuffix(name, ".fifo"), "expected %q to omit .fifo suffix", name)
			}
		})
	}
}

func TestRdsInstanceIdentifierAutonaming(t *testing.T) {
	t.Parallel()

	field := Provider().Resources["aws_db_instance"].Fields["identifier"]
	require.NotNil(t, field.Default)
	assert.True(t, field.Default.AutoNamed)
	require.NotNil(t, field.Default.ComputeDefault)

	tests := []struct {
		name        string
		opts        tfbridge.ComputeDefaultOptions
		want        string
		wantPattern *regexp.Regexp
		wantErr     string
	}{
		{
			name: "default keeps legacy name shape",
			opts: rdsIdentifierDefaultOptions("rds", resource.PropertyMap{}),
			wantPattern: regexp.MustCompile(
				`^rds[0-9a-f]{7}$`),
		},
		{
			name: "propose uses configured name",
			opts: withRdsIdentifierAutonaming(
				rdsIdentifierDefaultOptions("rds", resource.PropertyMap{}),
				"dev-rds", info.ComputeDefaultAutonamingModePropose),
			want: "dev-rds",
		},
		{
			name: "enforce uses exact configured name",
			opts: withRdsIdentifierAutonaming(
				rdsIdentifierDefaultOptions("rds", resource.PropertyMap{}),
				"Dev_RDS", info.ComputeDefaultAutonamingModeEnforce),
			want: "Dev_RDS",
		},
		{
			name: "disable errors when identifier is absent",
			opts: withRdsIdentifierAutonaming(
				rdsIdentifierDefaultOptions("rds", resource.PropertyMap{}),
				"dev-rds", info.ComputeDefaultAutonamingModeDisable),
			wantErr: "automatic naming is disabled",
		},
		{
			name: "sqlserver default preserves shorter legacy suffix",
			opts: rdsIdentifierDefaultOptions("sqlserver-db", resource.PropertyMap{
				"engine": resource.NewStringProperty("sqlserver-ex"),
			}),
			wantPattern: regexp.MustCompile(
				`^sqlserver-db[0-9a-f]{3}$`),
		},
		{
			name: "prior state reuses existing identifier",
			opts: withRdsIdentifierAutonaming(
				withRdsIdentifierPriorValue(
					rdsIdentifierDefaultOptions("rds", resource.PropertyMap{}), "existing-rds"),
				"dev-rds", info.ComputeDefaultAutonamingModePropose),
			want: "existing-rds",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			actual, err := field.Default.ComputeDefault(context.Background(), tt.opts)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			name, ok := actual.(string)
			require.Truef(t, ok, "expected string result, got %T", actual)
			if tt.want != "" {
				assert.Equal(t, tt.want, name)
			}
			if tt.wantPattern != nil {
				assert.Regexp(t, tt.wantPattern, name)
			}
		})
	}
}

func rdsIdentifierDefaultOptions(
	urnName string, properties resource.PropertyMap,
) tfbridge.ComputeDefaultOptions {
	return tfbridge.ComputeDefaultOptions{
		URN:        resource.NewURN("stack", "project", "", "aws:index/resource:Resource", urnName),
		Properties: properties,
		Seed:       []byte("test-seed"),
	}
}

func withRdsIdentifierAutonaming(
	opts tfbridge.ComputeDefaultOptions,
	proposedName string, mode info.ComputeDefaultAutonamingOptionsMode,
) tfbridge.ComputeDefaultOptions {
	opts.Autonaming = &info.ComputeDefaultAutonamingOptions{
		ProposedName: proposedName,
		Mode:         mode,
	}
	return opts
}

func withRdsIdentifierPriorValue(
	opts tfbridge.ComputeDefaultOptions, value string,
) tfbridge.ComputeDefaultOptions {
	opts.PriorState = resource.PropertyMap{
		"identifier": resource.NewStringProperty(value),
	}
	opts.PriorValue = resource.NewStringProperty(value)
	return opts
}

func TestExtractTags(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		vars     resource.PropertyMap
		prop     resource.PropertyKey
		expected map[string]string
	}{
		{
			name: "valid tags",
			vars: resource.PropertyMap{
				"tags": resource.NewObjectProperty(resource.PropertyMap{
					"Name": resource.NewStringProperty("example"),
					"Env":  resource.NewStringProperty("production"),
				}),
			},
			prop: "tags",
			expected: map[string]string{
				"Name": "example",
				"Env":  "production",
			},
		},
		{
			name: "no tags",
			vars: resource.PropertyMap{
				"tags": resource.NewObjectProperty(resource.PropertyMap{}),
			},
			prop:     "tags",
			expected: map[string]string{},
		},
		{
			name: "non-string tags",
			vars: resource.PropertyMap{
				"tags": resource.NewObjectProperty(resource.PropertyMap{
					"Name":  resource.NewStringProperty("example"),
					"Count": resource.NewNumberProperty(1),
				}),
			},
			prop: "tags",
			expected: map[string]string{
				"Name": "example",
			},
		},
		{
			name:     "missing tags property",
			vars:     resource.PropertyMap{},
			prop:     "tags",
			expected: nil,
		},
		{
			name: "tags property is not an object",
			vars: resource.PropertyMap{
				"tags": resource.NewStringProperty("not-an-object"),
			},
			prop:     "tags",
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := extractTags(tt.vars, tt.prop)
			assert.Equal(t, tt.expected, actual)
		})
	}
}
