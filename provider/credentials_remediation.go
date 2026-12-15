package provider

import (
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/blang/semver"
	awsbase "github.com/hashicorp/aws-sdk-go-base/v2"
	"github.com/mitchellh/go-homedir"

	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfbridge"
)

type awsSignInCommand struct {
	args []string
	// minVersion is the first AWS CLI release with the command.
	minVersion semver.Version
	// takesRegion is whether the command asks for a region unless it is given one.
	takesRegion bool
	// noBrowserFlag makes the command sign in on another device when there is no local browser.
	noBrowserFlag string
}

var (
	awsLogin = &awsSignInCommand{
		args: []string{"login"}, minVersion: semver.MustParse("2.32.0"),
		takesRegion: true, noBrowserFlag: "--remote",
	}
	awsSSOLogin = &awsSignInCommand{
		args: []string{"sso", "login"}, minVersion: semver.MustParse("2.0.0"),
		noBrowserFlag: "--no-browser",
	}
)

const awsCLIProgram = "aws"

const awsCLIVersionTimeout = 10 * time.Second

// awsCLI is replaceable in tests.
type awsCLI struct {
	// version returns the output of `aws --version`.
	version func(ctx context.Context) ([]byte, error)
	getenv  func(key string) string
}

var systemAWSCLI = awsCLI{
	version: func(context.Context) ([]byte, error) { return systemAWSCLIVersion() },
	getenv:  os.Getenv,
}

// systemAWSCLIVersion is cached because starting the AWS CLI is slow. It does not use the caller's context, so that a
// cancelled call does not leave its error cached for later ones.
var systemAWSCLIVersion = cachedAWSCLIVersion()

func cachedAWSCLIVersion() func() ([]byte, error) {
	return sync.OnceValues(func() ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), awsCLIVersionTimeout)
		defer cancel()
		return exec.CommandContext(ctx, awsCLIProgram, "--version").Output()
	})
}

// parseAWSCLIVersion parses the output of `aws --version`, such as
// "aws-cli/2.32.0 Python/3.13.9 Darwin/24.6.0 source/arm64".
func parseAWSCLIVersion(output []byte) (semver.Version, bool) {
	fields := strings.Fields(string(output))
	if len(fields) == 0 {
		return semver.Version{}, false
	}
	version, ok := strings.CutPrefix(fields[0], "aws-cli/")
	if !ok {
		return semver.Version{}, false
	}
	v, err := semver.ParseTolerant(version)
	return v, err == nil
}

// remediation returns false when the AWS CLI on this machine cannot run the command.
func (c *awsSignInCommand) remediation(
	ctx context.Context, cli awsCLI, config *awsbase.Config,
) (tfbridge.CommandRemediation, bool) {
	out, err := cli.version(ctx)
	if version, ok := parseAWSCLIVersion(out); err != nil || !ok || version.LT(c.minVersion) {
		log.Printf("[DEBUG] pulumi-aws: not offering `aws %s`: AWS CLI version %q, error: %v",
			strings.Join(c.args, " "), strings.TrimSpace(string(out)), err)
		return tfbridge.CommandRemediation{}, false
	}

	// `aws login` otherwise follows a successful sign-in with an offer to set up AI coding agents.
	env := map[string]string{"AWS_CLI_AGENT_TOOLKIT_HINT_DISABLED": "true"}
	configFile, ok := configFileOverride(cli, config)
	if !ok {
		log.Printf("[DEBUG] pulumi-aws: not offering `aws %s`: the AWS CLI cannot use the shared config files %q",
			strings.Join(c.args, " "), config.SharedConfigFiles)
		return tfbridge.CommandRemediation{}, false
	}
	if configFile != "" {
		env["AWS_CONFIG_FILE"] = configFile
	}

	command := append([]string{awsCLIProgram}, c.args...)
	if config.Profile != "" {
		command = append(command, "--profile", config.Profile)
	}
	if c.takesRegion && config.Region != "" {
		command = append(command, "--region", config.Region)
	}
	if cli.getenv("SSH_CONNECTION") != "" || cli.getenv("SSH_TTY") != "" {
		command = append(command, c.noBrowserFlag)
	}
	return tfbridge.CommandRemediation{
		Description: "Sign in to AWS",
		Command:     command,
		Env:         env,
	}, true
}

// configFileOverride returns the AWS_CONFIG_FILE that makes the AWS CLI use the same shared config file as the
// provider, or "" if it already does. The AWS CLI takes a single file, so it returns false when there are several.
func configFileOverride(cli awsCLI, config *awsbase.Config) (string, bool) {
	switch len(config.SharedConfigFiles) {
	case 0:
		return "", true
	case 1:
	default:
		return "", false
	}

	cliFile := cli.getenv("AWS_CONFIG_FILE")
	if cliFile == "" {
		cliFile = "~/.aws/config"
	}
	if cliFile, err := homedir.Expand(cliFile); err == nil && cliFile == config.SharedConfigFiles[0] {
		return "", true
	}
	// The command may not run in the provider's working directory.
	file, err := filepath.Abs(config.SharedConfigFiles[0])
	return file, err == nil
}
