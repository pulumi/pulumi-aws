// Copyright 2016-2026, Pulumi Corporation.  All rights reserved.

package examples

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/session"
	appconfigsdk "github.com/aws/aws-sdk-go/service/appconfig"
	s3sdk "github.com/aws/aws-sdk-go/service/s3"
	"github.com/pulumi/providertest/pulumitest"
	"github.com/pulumi/providertest/pulumitest/assertdiff"
	"github.com/pulumi/providertest/pulumitest/optnewstack"
	"github.com/pulumi/providertest/pulumitest/opttest"
	"github.com/pulumi/providertest/pulumitest/plandiff"
	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optpreview"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optup"
	"github.com/pulumi/pulumi/sdk/v3/go/common/apitype"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	tagsUpgradeBaselineVersion   = "7.55.0"
	tagsUpgradeV6BaselineVersion = "6.83.4"
)

type tagRefreshMode struct {
	name       string
	refresh    bool
	runProgram bool
}

func (m tagRefreshMode) previewOpts(extra ...optpreview.Option) []optpreview.Option {
	var opts []optpreview.Option
	if m.refresh {
		opts = append(opts, optpreview.Refresh())
	}
	if m.runProgram {
		opts = append(opts, optpreview.RunProgram(true))
	}
	return append(opts, extra...)
}

func (m tagRefreshMode) upOpts(extra ...optup.Option) []optup.Option {
	var opts []optup.Option
	if m.refresh {
		opts = append(opts, optup.Refresh())
	}
	if m.runProgram {
		opts = append(opts, optup.RunProgram(true))
	}
	return append(opts, extra...)
}

var allTagRefreshModes = []tagRefreshMode{
	{name: "no-refresh"},
	{name: "refresh", refresh: true},
	{name: "refresh-run-program", refresh: true, runProgram: true},
}

type tagsProgramState struct {
	DefaultTags  map[string]string
	ResourceTags map[string]string
	IgnoreKeys   []string
}

func (st tagsProgramState) expectedTags() map[string]string {
	merged := map[string]string{}
	maps.Copy(merged, st.DefaultTags)
	maps.Copy(merged, st.ResourceTags)
	for _, k := range st.IgnoreKeys {
		delete(merged, k)
	}
	return merged
}

// TestTagsMatrix verifies end-to-end tagging behavior across both SDKv2 (S3 Bucket,
// AppConfig Application) and Plugin Framework (AppConfig Environment) resources,
// asserting Pulumi outputs, zero verification diagnostics, and live AWS tags.
func TestTagsMatrix(t *testing.T) {
	t.Parallel()
	skipIfShort(t)

	region := getEnvRegion(t)
	providerBinDir := filepath.Join(getCwd(t), "..", "bin")

	t.Run("lifecycle", func(t *testing.T) {
		t.Parallel()

		steps := []struct {
			purpose string
			state   tagsProgramState
		}{
			{
				purpose: "initial deployment without tags",
				state:   tagsProgramState{},
			},
			{
				purpose: "add first default tag",
				state:   tagsProgramState{DefaultTags: map[string]string{"foo": "bar"}},
			},
			{
				purpose: "change default tag value",
				state:   tagsProgramState{DefaultTags: map[string]string{"foo": "quux"}},
			},
			{
				purpose: "add resource tag alongside default tag",
				state: tagsProgramState{
					DefaultTags:  map[string]string{"foo": "quux"},
					ResourceTags: map[string]string{"fizz": "buzz"},
				},
			},
			{
				purpose: "shadow default tag with resource tag",
				state: tagsProgramState{
					DefaultTags:  map[string]string{"foo": "quux"},
					ResourceTags: map[string]string{"fizz": "buzz", "foo": "bar"},
				},
			},
			{
				purpose: "drop resource tags keeping default tag",
				state:   tagsProgramState{DefaultTags: map[string]string{"foo": "quux"}},
			},
			{
				purpose: "add second default tag",
				state:   tagsProgramState{DefaultTags: map[string]string{"foo": "quux", "thwomp": "pow"}},
			},
			{
				purpose: "remove one of two default tags",
				state:   tagsProgramState{DefaultTags: map[string]string{"thwomp": "pow"}},
			},
			{
				purpose: "remove all default tags (omitted defaultTags block)",
				state:   tagsProgramState{},
			},
			{
				purpose: "add default tag then remove via empty map",
				state:   tagsProgramState{DefaultTags: map[string]string{"temp": "val"}},
			},
			{
				purpose: "remove all default tags (empty map)",
				state:   tagsProgramState{DefaultTags: map[string]string{}},
			},
		}

		for _, mode := range allTagRefreshModes {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()

				dir := t.TempDir()
				writeTagsMatrixProgram(t, dir, "tags-lifecycle-"+mode.name, steps[0].state)

				pt := pulumitest.NewPulumiTest(t, dir,
					opttest.SkipInstall(),
					opttest.LocalProviderPath("aws", providerBinDir),
				)
				pt.SetConfig(t, "aws:region", region)

				res := pt.Up(t)
				assertNoTagDiagnostics(t, res.StdOut, res.StdErr, steps[0].purpose)
				assertTagsMatrixOutputsAndAWS(t, region, res.Outputs, steps[0].state.expectedTags(), steps[0].purpose)

				prevState := steps[0].state
				for i, step := range steps[1:] {
					stepLabel := fmt.Sprintf("step %d (%s): %s", i+1, mode.name, step.purpose)
					writeTagsMatrixProgram(t, pt.WorkingDir(), "tags-lifecycle-"+mode.name, step.state)

					prev := pt.Preview(t, mode.previewOpts(optpreview.Diff())...)
					diff := pt.LastDiff()
					assertNoTagDiagnostics(t, prev.StdOut, prev.StdErr, stepLabel+" preview")
					assertNoReplacementsOrDeletes(t, diff)
					for _, resName := range []string{"bucket", "app", "env"} {
						assertDisplayedTagDiffValid(t, diff, resName,
							prevState.ResourceTags, step.state.ResourceTags,
							prevState.expectedTags(), step.state.expectedTags(),
							stepLabel+" preview")
					}

					res = pt.Up(t, mode.upOpts()...)
					assertNoTagDiagnostics(t, res.StdOut, res.StdErr, stepLabel+" up")
					assertNoReplacementsOrDeletes(t, pt.LastDiff())
					assertTagsMatrixOutputsAndAWS(t, region, res.Outputs, step.state.expectedTags(), stepLabel)
					prevState = step.state
				}

				// Steady-state no-op check under the same refresh mode.
				noopPrev := pt.Preview(t, mode.previewOpts(optpreview.Diff(), optpreview.ExpectNoChanges())...)
				assertNoTagDiagnostics(t, noopPrev.StdOut, noopPrev.StdErr, mode.name+" steady-state preview")
				assertdiff.HasNoChanges(t, pt.LastDiff())
			})
		}
	})

	t.Run("combinations", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name string
			s1   tagsProgramState
			s2   tagsProgramState
		}{
			{
				name: "maintain-simple-tag",
				s1:   tagsProgramState{ResourceTags: map[string]string{"x": "s"}},
				s2:   tagsProgramState{ResourceTags: map[string]string{"x": "s"}},
			},
			{
				name: "add-simple-tag",
				s1:   tagsProgramState{},
				s2:   tagsProgramState{ResourceTags: map[string]string{"x": "s"}},
			},
			{
				name: "add-empty-tag",
				s1:   tagsProgramState{},
				s2:   tagsProgramState{ResourceTags: map[string]string{"x": ""}},
			},
			{
				name: "remove-empty-default-tag",
				s1:   tagsProgramState{DefaultTags: map[string]string{"x": "", "y": ""}},
				s2:   tagsProgramState{DefaultTags: map[string]string{"x": ""}},
			},
			{
				name: "remove-empty-resource-tag",
				s1: tagsProgramState{
					DefaultTags:  map[string]string{"x": "", "y": "s"},
					ResourceTags: map[string]string{"x": "", "y": ""},
				},
				s2: tagsProgramState{
					DefaultTags:  map[string]string{},
					ResourceTags: map[string]string{"x": ""},
				},
			},
			// Tracked upstream in hashicorp/terraform-provider-aws#37297 and pulumi/pulumi-aws#5517:
			// removing a resource tag whose key also exists in defaultTags with value "".
			// {
			// 	name: "with-default-tags-remove-resource-tags",
			// 	s1:   tagsProgramState{DefaultTags: map[string]string{"x": "s", "y": ""}, ResourceTags: map[string]string{"x": "s", "y": "s"}},
			// 	s2:   tagsProgramState{DefaultTags: map[string]string{"x": "", "y": ""}, ResourceTags: map[string]string{}},
			// },
			// {
			// 	name: "default-tags-removed-when-resource-tags-added",
			// 	s1:   tagsProgramState{DefaultTags: map[string]string{"x": "", "y": "s"}, ResourceTags: nil},
			// 	s2:   tagsProgramState{DefaultTags: map[string]string{"x": "s", "y": ""}, ResourceTags: map[string]string{"x": "s"}},
			// },
			// {
			// 	name: "regress-2",
			// 	s1:   tagsProgramState{DefaultTags: map[string]string{}, ResourceTags: map[string]string{"x": "s", "y": ""}},
			// 	s2:   tagsProgramState{DefaultTags: map[string]string{"x": ""}, ResourceTags: map[string]string{}},
			// },
			{
				name: "only-default-tags-remove-all",
				s1:   tagsProgramState{DefaultTags: map[string]string{"x": "s", "y": "s"}, ResourceTags: map[string]string{}},
				s2:   tagsProgramState{DefaultTags: map[string]string{}, ResourceTags: map[string]string{}},
			},
			{
				name: "replace-tags-with-empty",
				s1: tagsProgramState{
					DefaultTags:  map[string]string{"x": "s"},
					ResourceTags: nil,
				},
				s2: tagsProgramState{
					DefaultTags:  map[string]string{"x": "", "y": "s"},
					ResourceTags: map[string]string{"x": "", "y": ""},
				},
			},
			{
				name: "maintain-matching-default-and-resource-tags",
				s1: tagsProgramState{
					DefaultTags:  map[string]string{"x": "s", "y": "s"},
					ResourceTags: map[string]string{"x": "s", "y": "s"},
				},
				s2: tagsProgramState{
					DefaultTags:  map[string]string{"x": "s", "y": "s"},
					ResourceTags: map[string]string{"x": "s", "y": "s"},
				},
			},
			{
				name: "regress-1-empty-resource-shadowing-default",
				s1:   tagsProgramState{DefaultTags: map[string]string{"x": "s"}, ResourceTags: map[string]string{"x": "", "y": ""}},
				s2:   tagsProgramState{DefaultTags: map[string]string{"x": "s"}, ResourceTags: map[string]string{"x": "", "y": ""}},
			},
			{
				name: "regress-3-drop-default-keep-empty-resource",
				s1:   tagsProgramState{DefaultTags: map[string]string{"x": "", "y": "s"}, ResourceTags: map[string]string{"x": "s", "y": "s"}},
				s2:   tagsProgramState{DefaultTags: map[string]string{}, ResourceTags: map[string]string{"x": "", "y": "s"}},
			},
		}

		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				dir := t.TempDir()
				writeTagsMatrixProgram(t, dir, "tags-combo-"+tc.name, tc.s1)

				pt := pulumitest.NewPulumiTest(t, dir,
					opttest.SkipInstall(),
					opttest.LocalProviderPath("aws", providerBinDir),
				)
				pt.SetConfig(t, "aws:region", region)

				res1 := pt.Up(t)
				assertNoTagDiagnostics(t, res1.StdOut, res1.StdErr, tc.name+" step1")
				assertTagsMatrixOutputsAndAWS(t, region, res1.Outputs, tc.s1.expectedTags(), tc.name+" step1")

				writeTagsMatrixProgram(t, pt.WorkingDir(), "tags-combo-"+tc.name, tc.s2)
				res2 := pt.Up(t)
				assertNoTagDiagnostics(t, res2.StdOut, res2.StdErr, tc.name+" step2")
				assertTagsMatrixOutputsAndAWS(t, region, res2.Outputs, tc.s2.expectedTags(), tc.name+" step2")
			})
		}
	})

	t.Run("ignore-tags", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		initial := tagsProgramState{
			DefaultTags: map[string]string{"foo": "bar"},
			IgnoreKeys:  []string{"external"},
		}
		writeTagsMatrixProgram(t, dir, "tags-ignore", initial)

		pt := pulumitest.NewPulumiTest(t, dir,
			opttest.SkipInstall(),
			opttest.LocalProviderPath("aws", providerBinDir),
		)
		pt.SetConfig(t, "aws:region", region)

		res1 := pt.Up(t)
		assertNoTagDiagnostics(t, res1.StdOut, res1.StdErr, "ignore-tags step1")
		assertTagsMatrixOutputsAndAWS(t, region, res1.Outputs, map[string]string{"foo": "bar"}, "ignore-tags step1")

		// Add an out-of-band ignored tag directly on the S3 bucket in AWS.
		bucketName, ok := res1.Outputs["bucketName"].Value.(string)
		require.True(t, ok, "missing bucketName output")
		require.NoError(t, putLiveBucketTags(region, bucketName, map[string]string{
			"foo":      "bar",
			"external": "out-of-band",
		}))

		// Remove all defaultTags: "foo" must be removed in AWS, while ignored "external" must be preserved.
		removed := tagsProgramState{
			DefaultTags: nil,
			IgnoreKeys:  []string{"external"},
		}
		writeTagsMatrixProgram(t, pt.WorkingDir(), "tags-ignore", removed)

		res2 := pt.Up(t)
		assertNoTagDiagnostics(t, res2.StdOut, res2.StdErr, "ignore-tags step2")
		assertOutputTagsEqual(t, res2.Outputs, "bucketTagsAll", map[string]string{}, "ignore-tags step2 bucket output")
		assertLiveTagsEqualWithRetry(t,
			map[string]string{"external": "out-of-band"},
			fetchLiveBucketTags(region, bucketName),
			"ignore-tags step2 live S3 bucket tags",
		)
	})
}

type tagsUpgradeProgramState struct {
	DefaultTags    map[string]string
	BothBucketTags map[string]string
}

// TestTagsProviderUpgrade verifies state compatibility when upgrading existing v7.x stacks
// (whose state records tagsAll in both inputs and outputs) to the local provider, and then
// running subsequent updates on the new state format, across all refresh modes.
func TestTagsProviderUpgrade(t *testing.T) {
	t.Parallel()
	skipIfShort(t)

	region := getEnvRegion(t)
	providerBinDir := filepath.Join(getCwd(t), "..", "bin")

	initialState := tagsUpgradeProgramState{
		DefaultTags:    map[string]string{"env": "prod"},
		BothBucketTags: map[string]string{"app": "web"},
	}

	t.Run("upgrade-untagged", func(t *testing.T) {
		t.Parallel()

		untaggedState := tagsUpgradeProgramState{}
		for _, mode := range allTagRefreshModes {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()

				pt := deployBaselineAndHandOffTagsUpgrade(t, region, providerBinDir, "tags-upg-untagged-"+mode.name, untaggedState)

				// 1. v7.x -> local untagged no-op: must produce zero changes and zero warnings.
				prev := pt.Preview(t, mode.previewOpts(optpreview.Diff(), optpreview.ExpectNoChanges())...)
				assertNoTagDiagnostics(t, prev.StdOut, prev.StdErr, mode.name+" upgrade-untagged preview")
				assertUpgradeResourcesUnchanged(t, pt.LastDiff())

				up := pt.Up(t, mode.upOpts(optup.ExpectNoChanges())...)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" upgrade-untagged up")
				assertUpgradeResourcesUnchanged(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, untaggedState, mode.name+" upgrade-untagged")

				// 2. Add defaultTags on upgraded untagged stack, then remove them all.
				addedState := tagsUpgradeProgramState{DefaultTags: map[string]string{"env": "dev"}}
				writeTagsUpgradeProgram(t, pt.WorkingDir(), "tags-upg-untagged-"+mode.name, addedState)
				up = pt.Up(t, mode.upOpts()...)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" untagged add-default-tags")
				assertNoReplacementsOrDeletes(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, addedState, mode.name+" untagged add-default-tags")

				writeTagsUpgradeProgram(t, pt.WorkingDir(), "tags-upg-untagged-"+mode.name, untaggedState)
				up = pt.Up(t, mode.upOpts()...)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" untagged remove-default-tags")
				assertNoReplacementsOrDeletes(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, untaggedState, mode.name+" untagged remove-default-tags")

				noopPrev := pt.Preview(t, mode.previewOpts(optpreview.Diff(), optpreview.ExpectNoChanges())...)
				assertNoTagDiagnostics(t, noopPrev.StdOut, noopPrev.StdErr, mode.name+" untagged post-removal noop")
				assertdiff.HasNoChanges(t, pt.LastDiff())
			})
		}
	})

	t.Run("upgrade-no-tag-change", func(t *testing.T) {
		t.Parallel()

		for _, mode := range allTagRefreshModes {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()

				pt := deployBaselineAndHandOffTagsUpgrade(t, region, providerBinDir, "tags-upg-noop-"+mode.name, initialState)

				// 1. v7.x -> local with NO tag changes: must produce zero updates/replacements/warnings.
				prev := pt.Preview(t, mode.previewOpts(optpreview.Diff(), optpreview.ExpectNoChanges())...)
				assertNoTagDiagnostics(t, prev.StdOut, prev.StdErr, mode.name+" upgrade-noop preview")
				assertUpgradeResourcesUnchanged(t, pt.LastDiff())

				up := pt.Up(t, mode.upOpts(optup.ExpectNoChanges())...)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" upgrade-noop up")
				assertUpgradeResourcesUnchanged(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, initialState, mode.name+" upgrade-noop")

				// 2. Update defaultTags on upgraded stack.
				updatedState := tagsUpgradeProgramState{
					DefaultTags:    map[string]string{"env": "staging"},
					BothBucketTags: map[string]string{"app": "web"},
				}
				writeTagsUpgradeProgram(t, pt.WorkingDir(), "tags-upg-noop-"+mode.name, updatedState)

				prev = pt.Preview(t, mode.previewOpts(optpreview.Diff())...)
				diff := pt.LastDiff()
				assertNoTagDiagnostics(t, prev.StdOut, prev.StdErr, mode.name+" update-default-tags preview")
				assertNoReplacementsOrDeletes(t, diff)
				for _, resName := range []string{"default-only-bucket", "app", "env"} {
					assertdiff.ResourceOp(t, diff, resName, apitype.OpUpdate)
					assertDisplayedTagDiffValid(t, diff, resName,
						nil, nil,
						initialState.DefaultTags, updatedState.DefaultTags,
						mode.name+" update-default-tags preview")
				}
				assertdiff.ResourceOp(t, diff, "both-tags-bucket", apitype.OpUpdate)
				assertDisplayedTagDiffValid(t, diff, "both-tags-bucket",
					initialState.BothBucketTags, updatedState.BothBucketTags,
					mergeTagsMap(initialState.DefaultTags, initialState.BothBucketTags),
					mergeTagsMap(updatedState.DefaultTags, updatedState.BothBucketTags),
					mode.name+" update-default-tags preview")

				up = pt.Up(t, mode.upOpts()...)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" update-default-tags")
				assertNoReplacementsOrDeletes(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, updatedState, mode.name+" update-default-tags")

				// 3. Remove all defaultTags on upgraded stack.
				removedState := tagsUpgradeProgramState{
					DefaultTags:    nil,
					BothBucketTags: map[string]string{"app": "web"},
				}
				writeTagsUpgradeProgram(t, pt.WorkingDir(), "tags-upg-noop-"+mode.name, removedState)
				up = pt.Up(t, mode.upOpts()...)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" remove-all-default-tags")
				assertNoReplacementsOrDeletes(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, removedState, mode.name+" remove-all-default-tags")

				// 4. new -> new no-op check.
				noopPrev := pt.Preview(t, mode.previewOpts(optpreview.Diff(), optpreview.ExpectNoChanges())...)
				assertNoTagDiagnostics(t, noopPrev.StdOut, noopPrev.StdErr, mode.name+" post-removal noop preview")
				assertdiff.HasNoChanges(t, pt.LastDiff())
			})
		}
	})

	t.Run("upgrade-remove-default-tags", func(t *testing.T) {
		t.Parallel()

		for _, mode := range allTagRefreshModes {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()

				pt := deployBaselineAndHandOffTagsUpgrade(t, region, providerBinDir, "tags-upg-rm-"+mode.name, initialState)

				// 1. v7.x -> local AND remove all defaultTags in the same operation.
				removedState := tagsUpgradeProgramState{
					DefaultTags:    nil,
					BothBucketTags: map[string]string{"app": "web"},
				}
				writeTagsUpgradeProgram(t, pt.WorkingDir(), "tags-upg-rm-"+mode.name, removedState)

				prev := pt.Preview(t, mode.previewOpts(optpreview.Diff())...)
				diff := pt.LastDiff()
				assertNoTagDiagnostics(t, prev.StdOut, prev.StdErr, mode.name+" upgrade-and-remove preview")
				assertNoReplacementsOrDeletes(t, diff)
				for _, resName := range []string{"default-only-bucket", "app", "env"} {
					assertdiff.ResourceOp(t, diff, resName, apitype.OpUpdate)
					assertDisplayedTagDiffValid(t, diff, resName, nil, nil, initialState.DefaultTags, nil, mode.name+" upgrade-and-remove preview")
				}
				assertdiff.ResourceOp(t, diff, "both-tags-bucket", apitype.OpUpdate)
				assertDisplayedTagDiffValid(t, diff, "both-tags-bucket",
					initialState.BothBucketTags, removedState.BothBucketTags,
					mergeTagsMap(initialState.DefaultTags, initialState.BothBucketTags), removedState.BothBucketTags,
					mode.name+" upgrade-and-remove preview")

				up := pt.Up(t, mode.upOpts()...)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" upgrade-and-remove up")
				assertNoReplacementsOrDeletes(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, removedState, mode.name+" upgrade-and-remove")

				// 2. new -> new no-op check.
				noopUp := pt.Up(t, mode.upOpts(optup.ExpectNoChanges())...)
				assertNoTagDiagnostics(t, noopUp.StdOut, noopUp.StdErr, mode.name+" new-to-new noop")
				assertdiff.HasNoChanges(t, pt.LastDiff())

				// 3. new -> new add defaultTags.
				addedState := tagsUpgradeProgramState{
					DefaultTags:    map[string]string{"env": "dev"},
					BothBucketTags: map[string]string{"app": "web"},
				}
				writeTagsUpgradeProgram(t, pt.WorkingDir(), "tags-upg-rm-"+mode.name, addedState)
				up = pt.Up(t, mode.upOpts()...)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" new-to-new add-default-tags")
				assertNoReplacementsOrDeletes(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, addedState, mode.name+" new-to-new add-default-tags")

				// 4. new -> new update defaultTags + resource tags.
				changedState := tagsUpgradeProgramState{
					DefaultTags:    map[string]string{"env": "qa"},
					BothBucketTags: map[string]string{"app": "api"},
				}
				writeTagsUpgradeProgram(t, pt.WorkingDir(), "tags-upg-rm-"+mode.name, changedState)
				up = pt.Up(t, mode.upOpts()...)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" new-to-new update-tags")
				assertNoReplacementsOrDeletes(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, changedState, mode.name+" new-to-new update-tags")

				// 5. new -> new remove all defaultTags again.
				finalState := tagsUpgradeProgramState{
					DefaultTags:    nil,
					BothBucketTags: map[string]string{"app": "api"},
				}
				writeTagsUpgradeProgram(t, pt.WorkingDir(), "tags-upg-rm-"+mode.name, finalState)
				up = pt.Up(t, mode.upOpts()...)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" new-to-new remove-all-default-tags")
				assertNoReplacementsOrDeletes(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, finalState, mode.name+" new-to-new remove-all-default-tags")
			})
		}
	})
}

// TestTagsProviderUpgradeFromV6 verifies upgrading directly from v6 (where applyTags copied
// defaultTags into both tags and tagsAll) to local v7 across all refresh modes, checking
// preview diffs, live AWS tag preservation/removal, and steady-state convergence.
func TestTagsProviderUpgradeFromV6(t *testing.T) {
	t.Parallel()
	skipIfShort(t)

	region := getEnvRegion(t)
	providerBinDir := filepath.Join(getCwd(t), "..", "bin")

	initialState := tagsUpgradeProgramState{
		DefaultTags:    map[string]string{"env": "prod"},
		BothBucketTags: map[string]string{"app": "web"},
	}

	t.Run("upgrade-no-tag-change", func(t *testing.T) {
		t.Parallel()

		for _, mode := range allTagRefreshModes {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()

				pt := deployBaselineVersionAndHandOffTagsUpgrade(
					t,
					region,
					providerBinDir,
					tagsUpgradeV6BaselineVersion,
					"aws:s3:BucketV2",
					"tags-v6-noop-"+mode.name,
					initialState,
				)

				// 1. v6 -> local v7 with no tag changes.
				prev := pt.Preview(t, mode.previewOpts(optpreview.Diff())...)
				diff := pt.LastDiff()
				t.Logf("[%s v6->v7 noop preview]\n%s", mode.name, prev.StdOut)
				assertNoTagDiagnostics(t, prev.StdOut, prev.StdErr, mode.name+" v6->v7 noop preview")
				assertNoReplacementsOrDeletes(t, diff)
				for _, resName := range []string{"default-only-bucket", "app"} {
					assertdiff.PropertyUnchanged(t, diff, resName, "tagsAll")
					assertDisplayedTagDiffValid(t, diff, resName,
						mergeTagsMap(initialState.DefaultTags, nil), nil,
						initialState.DefaultTags, initialState.DefaultTags,
						mode.name+" v6->v7 noop preview")
				}
				bothExpected := mergeTagsMap(initialState.DefaultTags, initialState.BothBucketTags)
				assertdiff.PropertyUnchanged(t, diff, "both-tags-bucket", "tagsAll")
				assertDisplayedTagDiffValid(t, diff, "both-tags-bucket",
					bothExpected, initialState.BothBucketTags,
					bothExpected, bothExpected,
					mode.name+" v6->v7 noop preview")
				assertdiff.PropertyUnchanged(t, diff, "env", "tagsAll")
				assertDisplayedTagDiffValid(t, diff, "env",
					nil, nil,
					initialState.DefaultTags, initialState.DefaultTags,
					mode.name+" v6->v7 noop preview")

				up := pt.Up(t, mode.upOpts()...)
				t.Logf("[%s v6->v7 noop up]\n%s", mode.name, up.StdOut)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" v6->v7 noop up")
				assertNoReplacementsOrDeletes(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, initialState, mode.name+" v6->v7 noop")

				// 2. Post-upgrade steady state must converge with zero changes.
				noopPrev := pt.Preview(t, mode.previewOpts(optpreview.Diff(), optpreview.ExpectNoChanges())...)
				assertNoTagDiagnostics(t, noopPrev.StdOut, noopPrev.StdErr, mode.name+" v6->v7 post-up noop")
				assertdiff.HasNoChanges(t, pt.LastDiff())

				// 3. Remove all defaultTags after v6->v7 upgrade.
				removedState := tagsUpgradeProgramState{
					DefaultTags:    nil,
					BothBucketTags: map[string]string{"app": "web"},
				}
				writeTagsUpgradeProgram(t, pt.WorkingDir(), "tags-v6-noop-"+mode.name, removedState)
				up = pt.Up(t, mode.upOpts()...)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" v6->v7 post-up remove-all-default-tags")
				assertNoReplacementsOrDeletes(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, removedState, mode.name+" v6->v7 post-up remove-all-default-tags")
			})
		}
	})

	t.Run("upgrade-remove-default-tags", func(t *testing.T) {
		t.Parallel()

		for _, mode := range allTagRefreshModes {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()

				pt := deployBaselineVersionAndHandOffTagsUpgrade(
					t,
					region,
					providerBinDir,
					tagsUpgradeV6BaselineVersion,
					"aws:s3:BucketV2",
					"tags-v6-rm-"+mode.name,
					initialState,
				)

				// 1. v6 -> local v7 AND remove all defaultTags in the same operation.
				removedState := tagsUpgradeProgramState{
					DefaultTags:    nil,
					BothBucketTags: map[string]string{"app": "web"},
				}
				writeTagsUpgradeProgram(t, pt.WorkingDir(), "tags-v6-rm-"+mode.name, removedState)

				prev := pt.Preview(t, mode.previewOpts(optpreview.Diff())...)
				diff := pt.LastDiff()
				t.Logf("[%s v6->v7 remove-default-tags preview]\n%s", mode.name, prev.StdOut)
				assertNoTagDiagnostics(t, prev.StdOut, prev.StdErr, mode.name+" v6->v7 remove-default-tags preview")
				assertNoReplacementsOrDeletes(t, diff)
				for _, resName := range []string{"default-only-bucket", "app"} {
					assertdiff.ResourceOp(t, diff, resName, apitype.OpUpdate)
					assertDisplayedTagDiffValid(t, diff, resName,
						mergeTagsMap(initialState.DefaultTags, nil), nil,
						initialState.DefaultTags, nil,
						mode.name+" v6->v7 remove-default-tags preview")
				}
				assertdiff.ResourceOp(t, diff, "both-tags-bucket", apitype.OpUpdate)
				assertDisplayedTagDiffValid(t, diff, "both-tags-bucket",
					mergeTagsMap(initialState.DefaultTags, initialState.BothBucketTags), removedState.BothBucketTags,
					mergeTagsMap(initialState.DefaultTags, initialState.BothBucketTags), removedState.BothBucketTags,
					mode.name+" v6->v7 remove-default-tags preview")
				assertdiff.ResourceOp(t, diff, "env", apitype.OpUpdate)
				assertDisplayedTagDiffValid(t, diff, "env",
					nil, nil,
					initialState.DefaultTags, nil,
					mode.name+" v6->v7 remove-default-tags preview")

				up := pt.Up(t, mode.upOpts()...)
				t.Logf("[%s v6->v7 remove-default-tags up]\n%s", mode.name, up.StdOut)
				assertNoTagDiagnostics(t, up.StdOut, up.StdErr, mode.name+" v6->v7 remove-default-tags up")
				assertNoReplacementsOrDeletes(t, pt.LastDiff())
				assertTagsUpgradeOutputsAndAWS(t, region, up.Outputs, removedState, mode.name+" v6->v7 remove-default-tags")

				// 2. Post-removal steady state must converge with zero changes.
				noopPrev := pt.Preview(t, mode.previewOpts(optpreview.Diff(), optpreview.ExpectNoChanges())...)
				assertNoTagDiagnostics(t, noopPrev.StdOut, noopPrev.StdErr, mode.name+" v6->v7 post-removal noop")
				assertdiff.HasNoChanges(t, pt.LastDiff())
			})
		}
	})
}

func deployBaselineAndHandOffTagsUpgrade(
	t *testing.T,
	region string,
	providerBinDir string,
	projectName string,
	initialState tagsUpgradeProgramState,
) *pulumitest.PulumiTest {
	t.Helper()
	return deployBaselineVersionAndHandOffTagsUpgrade(
		t,
		region,
		providerBinDir,
		tagsUpgradeBaselineVersion,
		"aws:s3:Bucket",
		projectName,
		initialState,
	)
}

func deployBaselineVersionAndHandOffTagsUpgrade(
	t *testing.T,
	region string,
	providerBinDir string,
	baselineVersion string,
	baselineBucketType string,
	projectName string,
	initialState tagsUpgradeProgramState,
) *pulumitest.PulumiTest {
	t.Helper()

	baselineDir := t.TempDir()
	writeTagsUpgradeProgramWithBucketType(t, baselineDir, projectName, baselineBucketType, initialState)

	baseTest := pulumitest.NewPulumiTest(t, baselineDir,
		opttest.SkipInstall(),
		opttest.AttachDownloadedPlugin("aws", baselineVersion),
		opttest.NewStackOptions(optnewstack.DisableAutoDestroy()),
	)
	baseTest.SetConfig(t, "aws:region", region)

	handedOff := false
	t.Cleanup(func() {
		if !handedOff {
			baseTest.Destroy(t)
		}
	})

	baseUp := baseTest.Up(t)
	assertTagsUpgradeOutputsAndAWS(t, region, baseUp.Outputs, initialState, "baseline "+baselineVersion)

	exported := baseTest.ExportStack(t)

	localDir := t.TempDir()
	writeTagsUpgradeProgram(t, localDir, projectName, initialState)

	localTest := pulumitest.NewPulumiTest(t, localDir,
		opttest.SkipInstall(),
		opttest.LocalProviderPath("aws", providerBinDir),
		opttest.NewStackOptions(optnewstack.EnableAutoDestroy()),
	)
	localTest.SetConfig(t, "aws:region", region)
	localTest.ImportStack(t, exported)
	handedOff = true

	return localTest
}

func writeTagsMatrixProgram(t *testing.T, dir, projectName string, st tagsProgramState) {
	t.Helper()

	var b strings.Builder
	fmt.Fprintf(&b, "name: %s\nruntime: yaml\nresources:\n", projectName)
	b.WriteString("  aws-provider:\n")
	b.WriteString("    type: pulumi:providers:aws\n")
	if st.DefaultTags != nil || len(st.IgnoreKeys) > 0 {
		b.WriteString("    properties:\n")
		if st.DefaultTags != nil {
			b.WriteString("      defaultTags:\n")
			writeYAMLStringMap(&b, 8, "tags", st.DefaultTags)
		}
		if len(st.IgnoreKeys) > 0 {
			b.WriteString("      ignoreTags:\n")
			b.WriteString("        keys:\n")
			for _, k := range st.IgnoreKeys {
				fmt.Fprintf(&b, "          - %s\n", strconv.Quote(k))
			}
		}
	}

	b.WriteString("  bucket:\n")
	b.WriteString("    type: aws:s3:Bucket\n")
	if st.ResourceTags != nil {
		b.WriteString("    properties:\n")
		writeYAMLStringMap(&b, 6, "tags", st.ResourceTags)
	}
	b.WriteString("    options:\n")
	b.WriteString("      provider: ${aws-provider}\n")

	b.WriteString("  app:\n")
	b.WriteString("    type: aws:appconfig:Application\n")
	if st.ResourceTags != nil {
		b.WriteString("    properties:\n")
		writeYAMLStringMap(&b, 6, "tags", st.ResourceTags)
	}
	b.WriteString("    options:\n")
	b.WriteString("      provider: ${aws-provider}\n")

	b.WriteString("  env:\n")
	b.WriteString("    type: aws:appconfig:Environment\n")
	b.WriteString("    properties:\n")
	b.WriteString("      applicationId: ${app.id}\n")
	if st.ResourceTags != nil {
		writeYAMLStringMap(&b, 6, "tags", st.ResourceTags)
	}
	b.WriteString("    options:\n")
	b.WriteString("      provider: ${aws-provider}\n")

	b.WriteString("outputs:\n")
	b.WriteString("  bucketName: ${bucket.bucket}\n")
	b.WriteString("  bucketTagsAll: ${bucket.tagsAll}\n")
	b.WriteString("  appArn: ${app.arn}\n")
	b.WriteString("  appTagsAll: ${app.tagsAll}\n")
	b.WriteString("  envArn: ${env.arn}\n")
	b.WriteString("  envTagsAll: ${env.tagsAll}\n")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "Pulumi.yaml"), []byte(b.String()), 0o600))
}

func writeTagsUpgradeProgram(t *testing.T, dir, projectName string, st tagsUpgradeProgramState) {
	t.Helper()
	writeTagsUpgradeProgramWithBucketType(t, dir, projectName, "aws:s3:Bucket", st)
}

func writeTagsUpgradeProgramWithBucketType(t *testing.T, dir, projectName, bucketType string, st tagsUpgradeProgramState) {
	t.Helper()

	var b strings.Builder
	fmt.Fprintf(&b, "name: %s\nruntime: yaml\nresources:\n", projectName)

	// Use a single explicit provider per stack so AttachDownloadedPlugin (attach mode)
	// does not multiplex multiple provider Configure calls onto one server instance.
	b.WriteString("  aws-provider:\n")
	b.WriteString("    type: pulumi:providers:aws\n")
	if st.DefaultTags != nil {
		b.WriteString("    properties:\n")
		b.WriteString("      defaultTags:\n")
		writeYAMLStringMap(&b, 8, "tags", st.DefaultTags)
	}

	b.WriteString("  default-only-bucket:\n")
	fmt.Fprintf(&b, "    type: %s\n", bucketType)
	b.WriteString("    options:\n")
	b.WriteString("      provider: ${aws-provider}\n")

	b.WriteString("  both-tags-bucket:\n")
	fmt.Fprintf(&b, "    type: %s\n", bucketType)
	if st.BothBucketTags != nil {
		b.WriteString("    properties:\n")
		writeYAMLStringMap(&b, 6, "tags", st.BothBucketTags)
	}
	b.WriteString("    options:\n")
	b.WriteString("      provider: ${aws-provider}\n")

	b.WriteString("  app:\n")
	b.WriteString("    type: aws:appconfig:Application\n")
	b.WriteString("    options:\n")
	b.WriteString("      provider: ${aws-provider}\n")

	b.WriteString("  env:\n")
	b.WriteString("    type: aws:appconfig:Environment\n")
	b.WriteString("    properties:\n")
	b.WriteString("      applicationId: ${app.id}\n")
	b.WriteString("    options:\n")
	b.WriteString("      provider: ${aws-provider}\n")

	b.WriteString("outputs:\n")
	b.WriteString("  defaultOnlyBucketName: ${default-only-bucket.bucket}\n")
	b.WriteString("  defaultOnlyBucketTagsAll: ${default-only-bucket.tagsAll}\n")
	b.WriteString("  bothTagsBucketName: ${both-tags-bucket.bucket}\n")
	b.WriteString("  bothTagsBucketTagsAll: ${both-tags-bucket.tagsAll}\n")
	b.WriteString("  appArn: ${app.arn}\n")
	b.WriteString("  appTagsAll: ${app.tagsAll}\n")
	b.WriteString("  envArn: ${env.arn}\n")
	b.WriteString("  envTagsAll: ${env.tagsAll}\n")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "Pulumi.yaml"), []byte(b.String()), 0o600))
}

func writeYAMLStringMap(b *strings.Builder, indent int, key string, m map[string]string) {
	pad := strings.Repeat(" ", indent)
	if len(m) == 0 {
		fmt.Fprintf(b, "%s%s: {}\n", pad, key)
		return
	}
	fmt.Fprintf(b, "%s%s:\n", pad, key)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(b, "%s  %s: %s\n", pad, strconv.Quote(k), strconv.Quote(m[k]))
	}
}

func assertNoTagDiagnostics(t *testing.T, stdout, stderr, context string) {
	t.Helper()
	assert.NotContainsf(t, stdout, "verification warning", "unexpected verification warning in stdout (%s)", context)
	assert.NotContainsf(t, stderr, "verification warning", "unexpected verification warning in stderr (%s)", context)
	assert.NotContainsf(t, stdout, "Argument is computed", "unexpected computed argument warning in stdout (%s)", context)
	assert.NotContainsf(t, stderr, "Argument is computed", "unexpected computed argument warning in stderr (%s)", context)

	for _, stream := range []struct {
		name string
		text string
	}{
		{name: "stdout", text: stdout},
		{name: "stderr", text: stderr},
	} {
		for _, line := range strings.Split(stream.text, "\n") {
			trimmed := strings.TrimSpace(line)
			lower := strings.ToLower(trimmed)
			if !strings.Contains(lower, "warning:") || strings.Contains(trimmed, "using pulumi-resource-aws from $PATH") {
				continue
			}
			if strings.Contains(lower, "tags") || strings.Contains(lower, "computed") {
				assert.Failf(t, "unexpected tag warning", "stream=%s context=%s line=%q", stream.name, context, trimmed)
			} else {
				t.Logf("ignoring non-tag warning: stream=%s context=%s line=%q", stream.name, context, trimmed)
			}
		}
	}
}

func assertNoReplacementsOrDeletes(t *testing.T, diff *plandiff.PlanDiff) {
	t.Helper()
	assertdiff.HasNoReplacements(t, diff)
	assertdiff.HasNoDeletes(t, diff)
}

func assertUpgradeResourcesUnchanged(t *testing.T, diff *plandiff.PlanDiff) {
	t.Helper()
	assertNoReplacementsOrDeletes(t, diff)
	for _, resName := range []string{"default-only-bucket", "both-tags-bucket", "app", "env"} {
		assertdiff.ResourceUnchanged(t, diff, resName)
	}
}

func mergeTagsMap(base, override map[string]string) map[string]string {
	merged := make(map[string]string, len(base)+len(override))
	maps.Copy(merged, base)
	maps.Copy(merged, override)
	return merged
}

func assertDisplayedTagDiffValid(
	t *testing.T,
	planDiff *plandiff.PlanDiff,
	resourceName string,
	oldTags, newTags, oldTagsAll, newTagsAll map[string]string,
	context string,
) {
	t.Helper()

	require.NotNilf(t, planDiff, "%s (%s): missing recorded PlanDiff", resourceName, context)
	require.NoErrorf(t, planDiff.Err(), "%s (%s): event stream errors in PlanDiff", resourceName, context)

	resDiff, err := planDiff.Resource(resourceName)
	require.NoErrorf(t, err, "%s (%s): missing resource in PlanDiff", resourceName, context)
	if resDiff.Op != apitype.OpUpdate || resDiff.Diff == nil {
		return
	}

	diff := resDiff.Diff
	if deletedTagsAll, hasDel := diff.Deletes[resource.PropertyKey("tagsAll")]; hasDel {
		assert.Emptyf(t, newTagsAll,
			"%s (%s): displayed diff shows full `- tagsAll` deletion (%v), but expected tagsAll is non-empty (%v)\n%s",
			resourceName, context, deletedTagsAll, newTagsAll, resDiff.String())
		if deletedTagsAll.IsObject() {
			for k, v := range deletedTagsAll.ObjectValue() {
				key := string(k)
				oldVal, existed := oldTagsAll[key]
				assert.Truef(t, existed, "%s (%s): displayed `- tagsAll` deletes key %q that was not in oldTagsAll\n%s", resourceName, context, key, resDiff.String())
				if existed && v.IsString() {
					assert.Equalf(t, oldVal, v.StringValue(), "%s (%s): displayed `- tagsAll.%s` had unexpected value\n%s", resourceName, context, key, resDiff.String())
				}
			}
		}
	}

	if addedTagsAll, hasAdd := diff.Adds[resource.PropertyKey("tagsAll")]; hasAdd {
		assert.Emptyf(t, oldTagsAll,
			"%s (%s): displayed diff shows full `+ tagsAll` addition (%v), but oldTagsAll was non-empty (%v)\n%s",
			resourceName, context, addedTagsAll, oldTagsAll, resDiff.String())
	}

	if updatedTagsAll, hasUpd := diff.Updates[resource.PropertyKey("tagsAll")]; hasUpd {
		if updatedTagsAll.Object != nil {
			for k, v := range updatedTagsAll.Object.Adds {
				key := string(k)
				wantVal, ok := newTagsAll[key]
				assert.Truef(t, ok, "%s (%s): displayed `~ tagsAll` adds unexpected key %q\n%s", resourceName, context, key, resDiff.String())
				_, wasOld := oldTagsAll[key]
				assert.Falsef(t, wasOld, "%s (%s): displayed `~ tagsAll` marks existing key %q as added\n%s", resourceName, context, key, resDiff.String())
				if ok && v.IsString() {
					assert.Equalf(t, wantVal, v.StringValue(), "%s (%s): displayed `+ tagsAll.%s` mismatch\n%s", resourceName, context, key, resDiff.String())
				}
			}
			for k, v := range updatedTagsAll.Object.Deletes {
				key := string(k)
				oldVal, wasOld := oldTagsAll[key]
				assert.Truef(t, wasOld, "%s (%s): displayed `~ tagsAll` deletes key %q not in oldTagsAll\n%s", resourceName, context, key, resDiff.String())
				_, stillNew := newTagsAll[key]
				assert.Falsef(t, stillNew, "%s (%s): displayed `~ tagsAll` deletes key %q that is still present in newTagsAll\n%s", resourceName, context, key, resDiff.String())
				if wasOld && v.IsString() {
					assert.Equalf(t, oldVal, v.StringValue(), "%s (%s): displayed `- tagsAll.%s` mismatch\n%s", resourceName, context, key, resDiff.String())
				}
			}
			for k, vd := range updatedTagsAll.Object.Updates {
				key := string(k)
				oldVal, wasOld := oldTagsAll[key]
				newVal, stillNew := newTagsAll[key]
				assert.Truef(t, wasOld && stillNew, "%s (%s): displayed `~ tagsAll.%s` update must exist in both old and new\n%s", resourceName, context, key, resDiff.String())
				if wasOld && vd.Old.IsString() {
					assert.Equalf(t, oldVal, vd.Old.StringValue(), "%s (%s): displayed `~ tagsAll.%s` old value mismatch\n%s", resourceName, context, key, resDiff.String())
				}
				if stillNew && vd.New.IsString() {
					assert.Equalf(t, newVal, vd.New.StringValue(), "%s (%s): displayed `~ tagsAll.%s` new value mismatch\n%s", resourceName, context, key, resDiff.String())
				}
			}
		} else if len(newTagsAll) > 0 {
			assert.Falsef(t, updatedTagsAll.New.IsNull(),
				"%s (%s): displayed `~ tagsAll` has null new value when newTagsAll is non-empty (%v)\n%s", resourceName, context, newTagsAll, resDiff.String())
		}
	}

	if deletedTags, hasDel := diff.Deletes[resource.PropertyKey("tags")]; hasDel {
		assert.Emptyf(t, newTags,
			"%s (%s): displayed diff shows full `- tags` deletion (%v), but expected resource tags is non-empty (%v)\n%s",
			resourceName, context, deletedTags, newTags, resDiff.String())
	}
}

func assertTagsMatrixOutputsAndAWS(
	t *testing.T,
	region string,
	outputs auto.OutputMap,
	expected map[string]string,
	context string,
) {
	t.Helper()

	assertOutputTagsEqual(t, outputs, "bucketTagsAll", expected, context+" bucket output")
	assertOutputTagsEqual(t, outputs, "appTagsAll", expected, context+" app output")
	assertOutputTagsEqual(t, outputs, "envTagsAll", expected, context+" env output")

	bucketName, ok := outputs["bucketName"].Value.(string)
	require.True(t, ok, "missing bucketName output (%s)", context)
	assertLiveTagsEqualWithRetry(t, expected, fetchLiveBucketTags(region, bucketName), context+" live S3 bucket tags")

	appArn, ok := outputs["appArn"].Value.(string)
	require.True(t, ok, "missing appArn output (%s)", context)
	assertLiveTagsEqualWithRetry(t, expected, fetchLiveAppConfigTags(region, appArn), context+" live AppConfig app tags")

	envArn, ok := outputs["envArn"].Value.(string)
	require.True(t, ok, "missing envArn output (%s)", context)
	assertLiveTagsEqualWithRetry(t, expected, fetchLiveAppConfigTags(region, envArn), context+" live AppConfig env tags")
}

func assertTagsUpgradeOutputsAndAWS(
	t *testing.T,
	region string,
	outputs auto.OutputMap,
	st tagsUpgradeProgramState,
	context string,
) {
	t.Helper()

	defaultOnlyExpected := normStringTags(st.DefaultTags)
	bothExpected := map[string]string{}
	maps.Copy(bothExpected, st.DefaultTags)
	maps.Copy(bothExpected, st.BothBucketTags)

	assertOutputTagsEqual(t, outputs, "defaultOnlyBucketTagsAll", defaultOnlyExpected, context+" defaultOnlyBucket output")
	assertOutputTagsEqual(t, outputs, "bothTagsBucketTagsAll", bothExpected, context+" bothTagsBucket output")
	assertOutputTagsEqual(t, outputs, "appTagsAll", defaultOnlyExpected, context+" app output")
	assertOutputTagsEqual(t, outputs, "envTagsAll", defaultOnlyExpected, context+" env output")

	defaultOnlyName, ok := outputs["defaultOnlyBucketName"].Value.(string)
	require.True(t, ok, "missing defaultOnlyBucketName (%s)", context)
	assertLiveTagsEqualWithRetry(t, defaultOnlyExpected, fetchLiveBucketTags(region, defaultOnlyName), context+" live defaultOnly S3 bucket tags")

	bothName, ok := outputs["bothTagsBucketName"].Value.(string)
	require.True(t, ok, "missing bothTagsBucketName (%s)", context)
	assertLiveTagsEqualWithRetry(t, bothExpected, fetchLiveBucketTags(region, bothName), context+" live bothTags S3 bucket tags")

	appArn, ok := outputs["appArn"].Value.(string)
	require.True(t, ok, "missing appArn (%s)", context)
	assertLiveTagsEqualWithRetry(t, defaultOnlyExpected, fetchLiveAppConfigTags(region, appArn), context+" live AppConfig app tags")

	envArn, ok := outputs["envArn"].Value.(string)
	require.True(t, ok, "missing envArn (%s)", context)
	assertLiveTagsEqualWithRetry(t, defaultOnlyExpected, fetchLiveAppConfigTags(region, envArn), context+" live AppConfig env tags")
}

func assertOutputTagsEqual(t *testing.T, outputs auto.OutputMap, key string, expected map[string]string, context string) {
	t.Helper()

	actual := map[string]string{}
	if out, ok := outputs[key]; ok && out.Value != nil {
		if raw, ok := out.Value.(map[string]any); ok {
			for k, v := range raw {
				if s, ok := v.(string); ok {
					actual[k] = s
				}
			}
		}
	}
	assert.Equal(t, normStringTags(expected), actual, "unexpected tagsAll output for %s (%s)", key, context)
}

func normStringTags(tags map[string]string) map[string]string {
	if tags == nil {
		return map[string]string{}
	}
	return tags
}

func assertLiveTagsEqualWithRetry(
	t *testing.T,
	expected map[string]string,
	fetch func() (map[string]string, error),
	msg string,
) {
	t.Helper()

	want := normStringTags(expected)
	var actual map[string]string
	var err error
	for attempt := range 3 {
		actual, err = fetch()
		if err == nil && assert.ObjectsAreEqual(want, normStringTags(actual)) {
			return
		}
		if attempt < 2 {
			t.Logf("Retrying live tag fetch (%s), attempt %d: actual=%v err=%v", msg, attempt+1, actual, err)
			time.Sleep(5 * time.Second)
		}
	}
	require.NoError(t, err, msg)
	assert.Equal(t, want, normStringTags(actual), msg)
}

func fetchLiveBucketTags(region, bucket string) func() (map[string]string, error) {
	return func() (map[string]string, error) {
		sess, err := session.NewSessionWithOptions(session.Options{
			SharedConfigState: session.SharedConfigEnable,
		})
		if err != nil {
			return nil, err
		}
		retries := 5
		client := s3sdk.New(sess, &aws.Config{
			Region:     aws.String(region),
			MaxRetries: &retries,
		})
		result, err := client.GetBucketTagging(&s3sdk.GetBucketTaggingInput{
			Bucket: aws.String(bucket),
		})
		if err != nil && strings.Contains(err.Error(), "NoSuchTagSet") {
			return map[string]string{}, nil
		}
		if err != nil {
			return nil, err
		}
		tags := make(map[string]string, len(result.TagSet))
		for _, tag := range result.TagSet {
			tags[aws.StringValue(tag.Key)] = aws.StringValue(tag.Value)
		}
		return tags, nil
	}
}

func putLiveBucketTags(region, bucket string, tags map[string]string) error {
	sess, err := session.NewSessionWithOptions(session.Options{
		SharedConfigState: session.SharedConfigEnable,
	})
	if err != nil {
		return err
	}
	retries := 5
	client := s3sdk.New(sess, &aws.Config{
		Region:     aws.String(region),
		MaxRetries: &retries,
	})
	tagSet := make([]*s3sdk.Tag, 0, len(tags))
	for k, v := range tags {
		tagSet = append(tagSet, &s3sdk.Tag{
			Key:   aws.String(k),
			Value: aws.String(v),
		})
	}
	_, err = client.PutBucketTagging(&s3sdk.PutBucketTaggingInput{
		Bucket:  aws.String(bucket),
		Tagging: &s3sdk.Tagging{TagSet: tagSet},
	})
	return err
}

func fetchLiveAppConfigTags(region, arn string) func() (map[string]string, error) {
	return func() (map[string]string, error) {
		sess, err := session.NewSessionWithOptions(session.Options{
			SharedConfigState: session.SharedConfigEnable,
		})
		if err != nil {
			return nil, err
		}
		retries := 5
		client := appconfigsdk.New(sess, &aws.Config{
			Region:     aws.String(region),
			MaxRetries: &retries,
		})
		out, err := client.ListTagsForResource(&appconfigsdk.ListTagsForResourceInput{
			ResourceArn: aws.String(arn),
		})
		if err != nil {
			return nil, err
		}
		tags := make(map[string]string, len(out.Tags))
		for k, v := range out.Tags {
			tags[k] = aws.StringValue(v)
		}
		return tags, nil
	}
}
