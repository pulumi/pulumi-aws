// Copyright 2016-2017, Pulumi Corporation.  All rights reserved.

package examples

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pulumi/providertest/pulumitest"
	"github.com/pulumi/providertest/pulumitest/opttest"
	"github.com/stretchr/testify/require"
)

func rootSdkPath() string {
	rootSdkPath, _ := filepath.Abs("../sdk")
	return rootSdkPath
}

func tidyGoModule(t *testing.T, workdir string) {
	t.Helper()
	cmd := exec.Command("go", "mod", "tidy")
	cmd.Dir = workdir
	out, err := cmd.CombinedOutput()
	require.NoErrorf(t, err, "go mod tidy failed:\n%s", out)
}

// Keep the Go release-verification example covered in normal CI.
func TestReleaseVerificationGo(t *testing.T) {
	test := pulumitest.NewPulumiTest(t, filepath.Join(getCwd(t), "webserver-go"),
		opttest.SkipInstall(),
		opttest.LocalProviderPath("aws", filepath.Join(getCwd(t), "..", "bin")),
		opttest.GoModReplacement("github.com/pulumi/pulumi-aws/sdk/v7", rootSdkPath()),
	)
	tidyGoModule(t, test.WorkingDir())
	test.SetConfig(t, "aws:region", getEnvRegion(t))

	runExampleLifecycle(t, test, exampleLifecycleOptions{})
}
