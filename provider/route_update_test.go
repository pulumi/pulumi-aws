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
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
)

// Regression test for pulumi/pulumi-aws#6817:
// Upgrading a pre-7.56.0 aws:ec2/route:Route without refresh plans an update for the
// newly-added computed-only igwFirewalls list. Patch 0028's early return in
// resourceRouteUpdate must call resourceRouteRead (without calling ReplaceRoute) so
// igwFirewalls is populated in state and the next Diff returns DIFF_NONE.
func TestRouteNoTargetChangeUpdatePopulatesIgwFirewalls(t *testing.T) {
	const (
		routeTableID = "rtb-0123456789abcdef0"
		gatewayID    = "igw-0123456789abcdef0"
		destCIDR     = "0.0.0.0/0"
		routeID      = "r-rtb-0123456789abcdef01080289494"
		routeURN     = "urn:pulumi:test::proj::aws:ec2/route:Route::route"
	)

	stsGetCallerIdentityXML := `
<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
	<GetCallerIdentityResult>
		<Arn>arn:aws:iam::123456789012:user/test</Arn>
		<UserId>AIDACKCEVSQ6C2EXAMPLE</UserId>
		<Account>123456789012</Account>
	</GetCallerIdentityResult>
	<ResponseMetadata>
		<RequestId>01234567-89ab-cdef-0123-456789abcdef</RequestId>
	</ResponseMetadata>
</GetCallerIdentityResponse>`

	describeRouteTablesXML := `
<DescribeRouteTablesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/">
	<requestId>01234567-89ab-cdef-0123-456789abcdef</requestId>
	<routeTableSet>
		<item>
			<routeTableId>` + routeTableID + `</routeTableId>
			<vpcId>vpc-0123456789abcdef0</vpcId>
			<routeSet>
				<item>
					<destinationCidrBlock>` + destCIDR + `</destinationCidrBlock>
					<gatewayId>` + gatewayID + `</gatewayId>
					<state>active</state>
					<origin>CreateRoute</origin>
				</item>
			</routeSet>
		</item>
	</routeTableSet>
</DescribeRouteTablesResponse>`

	var ec2Actions []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading request body: %v", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		vals, err := url.ParseQuery(string(body))
		if err != nil {
			t.Errorf("parsing request body: %v", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		action := vals.Get("Action")

		switch action {
		case "GetCallerIdentity":
			w.Header().Set("Content-Type", "text/xml")
			_, _ = w.Write([]byte(stsGetCallerIdentityXML))
		case "DescribeRouteTables":
			ec2Actions = append(ec2Actions, action)
			w.Header().Set("Content-Type", "text/xml")
			_, _ = w.Write([]byte(describeRouteTablesXML))
		default:
			ec2Actions = append(ec2Actions, action)
			t.Errorf("unexpected AWS API Action %q", action)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)

	t.Setenv("AWS_ENDPOINT_URL", server.URL)
	t.Setenv("AWS_SKIP_METADATA_API_CHECK", "true")
	t.Setenv("AWS_SKIP_CREDENTIALS_VALIDATION", "true")
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_SESSION_TOKEN", "test")
	t.Setenv("AWS_REGION", "us-west-2")
	t.Setenv("AWS_PROFILE", "")

	prov, err := testProviderServer()
	require.NoError(t, err)

	ctx := context.Background()
	_, err = prov.Configure(ctx, &pulumirpc.ConfigureRequest{
		Variables: map[string]string{
			"aws:config:region":                    "us-west-2",
			"aws:config:skipCredentialsValidation": "true",
			"aws:config:skipMetadataApiCheck":      "true",
			"aws:config:skipRequestingAccountId":   "true",
		},
	})
	require.NoError(t, err)

	// State captured from pre-7.56.0 provider: igwFirewalls is absent.
	oldState := mustStruct(t, map[string]any{
		"id":                   routeID,
		"routeTableId":         routeTableID,
		"destinationCidrBlock": destCIDR,
		"gatewayId":            gatewayID,
		"region":               "us-west-2",
		"origin":               "CreateRoute",
		"state":                "active",
	})
	inputs := mustStruct(t, map[string]any{
		"routeTableId":         routeTableID,
		"destinationCidrBlock": destCIDR,
		"gatewayId":            gatewayID,
		"region":               "us-west-2",
	})

	// Step 1: Initial Diff without refresh plans an update for the new computed list.
	diff1, err := prov.Diff(ctx, &pulumirpc.DiffRequest{
		Id:   routeID,
		Urn:  routeURN,
		Olds: oldState,
		News: inputs,
	})
	require.NoError(t, err)
	assert.Equal(t, pulumirpc.DiffResponse_DIFF_SOME, diff1.GetChanges())
	assert.Contains(t, diff1.GetDetailedDiff(), "igwFirewalls")

	// Step 2: Update skips ReplaceRoute, calls DescribeRouteTables via resourceRouteRead,
	// and writes igwFirewalls: [] into outputs.
	updateResp, err := prov.Update(ctx, &pulumirpc.UpdateRequest{
		Id:   routeID,
		Urn:  routeURN,
		Olds: oldState,
		News: inputs,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"DescribeRouteTables"}, ec2Actions)
	require.Contains(t, updateResp.GetProperties().GetFields(), "igwFirewalls")
	igwFirewalls := updateResp.GetProperties().GetFields()["igwFirewalls"].GetListValue()
	require.NotNil(t, igwFirewalls, "igwFirewalls should be a list, not null")
	assert.Empty(t, igwFirewalls.GetValues())

	// Step 3: Subsequent Diff must settle to DIFF_NONE (no perpetual loop).
	diff2, err := prov.Diff(ctx, &pulumirpc.DiffRequest{
		Id:   routeID,
		Urn:  routeURN,
		Olds: updateResp.GetProperties(),
		News: inputs,
	})
	require.NoError(t, err)
	assert.Equal(t, pulumirpc.DiffResponse_DIFF_NONE, diff2.GetChanges())
	assert.Empty(t, diff2.GetDetailedDiff())
}
