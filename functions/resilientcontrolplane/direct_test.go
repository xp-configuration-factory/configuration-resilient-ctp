package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/crossplane/function-sdk-go/errors"
	"github.com/crossplane/function-sdk-go/logging"
)

// fakeClouds is a server that takes the place of every host. It has the services
// that give out tokens, and the three APIs with the heartbeats, which answer as
// the test says.
type fakeClouds struct {
	server *httptest.Server

	mu       sync.Mutex
	requests []string // to the three APIs: method, URL, credentials and body
	tokens   []string // to the services for tokens: method and URL
}

// The hosts of the three APIs.
const (
	hostSSM     = "ssm.us-west-2.amazonaws.com"
	hostAzure   = "management.azure.com"
	hostStorage = "storage.googleapis.com"
)

// address is for the clients of tokens that don't take a transport.
func (f *fakeClouds) address() string { return strings.TrimPrefix(f.server.URL, "http://") }

// received are the requests so far. A read that was given up can still be under
// way.
func (f *fakeClouds) received() (requests, tokens []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests), slices.Clone(f.tokens)
}

// RoundTrip leads a request to the server, whatever its host.
func (f *fakeClouds) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = r.URL.Host
	r.URL.Scheme = "http"
	r.URL.Host = f.address()
	return http.DefaultTransport.RoundTrip(r)
}

func newFakeClouds(t *testing.T, api http.HandlerFunc) *fakeClouds {
	t.Helper()
	f := &fakeClouds{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Host {
		case hostSSM, hostAzure, hostStorage:
			body, _ := io.ReadAll(r.Body)
			credentials := r.Header.Get("Authorization")
			if key, _, ok := strings.Cut(credentials, "/"); ok { // AWS: the rest is the signature
				credentials = key + " " + r.Header.Get("X-Amz-Security-Token")
			}
			f.mu.Lock()
			f.requests = append(f.requests, strings.TrimSpace(strings.Join([]string{
				r.Method, r.Host + r.URL.String(), r.Header.Get("X-Amz-Target"), credentials, string(body)}, " | ")))
			f.mu.Unlock()
			api(w, r)
		default:
			f.mu.Lock()
			f.tokens = append(f.tokens, r.Method+" "+r.Host+r.URL.Path)
			f.mu.Unlock()
			f.giveToken(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

// giveToken answers what the clients ask on the way to a token.
func (f *fakeClouds) giveToken(w http.ResponseWriter, r *http.Request) {
	const tenant = "https://login.microsoftonline.com/tenant"
	switch r.Host + r.URL.Path {
	case "sts.eu-central-1.amazonaws.com/": // IAM roles for service accounts
		fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials>
			<AccessKeyId>irsa</AccessKeyId><SecretAccessKey>s</SecretAccessKey><SessionToken>session</SessionToken>
			<Expiration>%s</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case f.address() + "/v1/credentials": // EKS Pod Identity
		writeJSON(w, obj{"AccessKeyId": r.Header.Get("Authorization"), "SecretAccessKey": "s", "Token": "session",
			"Expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	case "login.microsoftonline.com/common/discovery/instance":
		writeJSON(w, obj{"tenant_discovery_endpoint": tenant + "/v2.0/.well-known/openid-configuration", "metadata": []any{}})
	case "login.microsoftonline.com/tenant/v2.0/.well-known/openid-configuration":
		writeJSON(w, obj{"issuer": tenant + "/v2.0", "authorization_endpoint": tenant + "/oauth2/v2.0/authorize",
			"token_endpoint": tenant + "/oauth2/v2.0/token"})
	case "login.microsoftonline.com/tenant/oauth2/v2.0/token": // Azure Workload Identity
		if r.FormValue("client_assertion") != "projected" {
			http.Error(w, "{}", http.StatusUnauthorized)
			return
		}
		writeJSON(w, obj{"access_token": "azure", "expires_in": 3600, "token_type": "Bearer"})
	case f.address() + "/computeMetadata/v1/instance/service-accounts/default/token": // GKE Workload Identity
		w.Header().Set("Metadata-Flavor", "Google")
		writeJSON(w, obj{"access_token": "gcp", "expires_in": 3600, "token_type": "Bearer"})
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// inPod gives the test the environment of a Pod, and nothing of this machine's.
func inPod(t *testing.T, env map[string]string) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		for _, prefix := range []string{"AWS_", "AZURE_", "GOOGLE_", "GCE_", "MSI_", "IDENTITY_"} {
			if strings.HasPrefix(name, prefix) {
				t.Setenv(name, "")
				_ = os.Unsetenv(name)
			}
		}
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	for name, value := range env {
		t.Setenv(name, value)
	}
}

func tokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("projected"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The environment that each cloud gives a Pod with an identity.
func irsa(t *testing.T, _ *fakeClouds) map[string]string {
	return map[string]string{"AWS_ROLE_ARN": "arn:aws:iam::123456789012:role/reader", "AWS_WEB_IDENTITY_TOKEN_FILE": tokenFile(t),
		"AWS_REGION": "eu-central-1"}
}

func podIdentity(t *testing.T, f *fakeClouds) map[string]string {
	return map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": f.server.URL + "/v1/credentials",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": tokenFile(t)}
}

func azureWorkloadIdentity(t *testing.T, _ *fakeClouds) map[string]string {
	return map[string]string{"AZURE_TENANT_ID": "tenant", "AZURE_CLIENT_ID": "client", "AZURE_FEDERATED_TOKEN_FILE": tokenFile(t),
		"AZURE_SUBSCRIPTION_ID": "subscription"}
}

func gkeWorkloadIdentity(_ *testing.T, f *fakeClouds) map[string]string {
	return map[string]string{"GCE_METADATA_HOST": f.address()}
}

var (
	inAWS   = member{id: "a", provider: providerAWS, region: "us-west-2"}
	inAzure = member{id: "b", provider: providerAzure, region: "eastus"}
	inGCP   = member{id: "c", provider: providerGCP, region: "us-east4"}
)

// ssmTags answers as SSM does when a parameter has these tags.
func ssmTags(w http.ResponseWriter, tags obj) {
	list := []any{}
	for k, v := range tags {
		list = append(list, obj{"Key": k, "Value": v})
	}
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	_ = json.NewEncoder(w).Encode(obj{"TagList": list})
}

// Each cloud is asked once, for the tags and nothing else, with the identity that
// it gives the Pod. The next run has the client and the token already.
func TestReadTags(t *testing.T) {
	const signed = "AWS4-HMAC-SHA256 Credential="
	tags := obj{"time": "1800000000", tagRole: roleLeader}
	cases := map[string]struct {
		env    func(*testing.T, *fakeClouds) map[string]string
		member member
		answer func(w http.ResponseWriter)
		want   string
		token  string // the request that got it
	}{
		"AWSWithIRSA": {
			irsa, inAWS, func(w http.ResponseWriter) { ssmTags(w, tags) },
			"POST | ssm.us-west-2.amazonaws.com/ | AmazonSSM.ListTagsForResource | " + signed + `irsa session | {"ResourceId":"recon-heartbeat-a","ResourceType":"Parameter"}`,
			// In the region of the Pod: the peer's may be down.
			"POST sts.eu-central-1.amazonaws.com/",
		},
		"AWSWithPodIdentity": {
			podIdentity, inAWS, func(w http.ResponseWriter) { ssmTags(w, tags) },
			"POST | ssm.us-west-2.amazonaws.com/ | AmazonSSM.ListTagsForResource | " + signed + `projected session | {"ResourceId":"recon-heartbeat-a","ResourceType":"Parameter"}`,
			"GET <server>/v1/credentials",
		},
		"AzureWithWorkloadIdentity": {
			azureWorkloadIdentity, inAzure, func(w http.ResponseWriter) { writeJSON(w, obj{"name": "recon-heartbeat-b", "tags": tags}) },
			"GET | management.azure.com/subscriptions/subscription/resourcegroups/recon-heartbeat-b?api-version=2021-04-01 |  | Bearer azure |",
			"POST login.microsoftonline.com/tenant/oauth2/v2.0/token",
		},
		"GCPWithWorkloadIdentity": {
			gkeWorkloadIdentity, inGCP, func(w http.ResponseWriter) { writeJSON(w, obj{"labels": tags}) },
			"GET | storage.googleapis.com/storage/v1/b/recon-heartbeat-c?fields=labels |  | Bearer gcp |",
			"GET <server>/computeMetadata/v1/instance/service-accounts/default/token",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeClouds(t, func(w http.ResponseWriter, _ *http.Request) { tc.answer(w) })
			inPod(t, tc.env(t, f))
			c := &clouds{transport: f}
			for range 2 {
				got, err := c.readTags(t.Context(), tc.member)
				if err != nil {
					t.Fatal(err)
				}
				if diff := cmp.Diff(map[string]string{"time": "1800000000", tagRole: roleLeader}, got); diff != "" {
					t.Errorf("tags (-want +got):\n%s", diff)
				}
			}
			requests, tokens := f.received()
			if diff := cmp.Diff([]string{tc.want, tc.want}, requests); diff != "" {
				t.Errorf("requests of two reads (-want +got):\n%s", diff)
			}
			token := strings.Replace(tc.token, "<server>", f.address(), 1)
			if n := len(slices.DeleteFunc(slices.Clone(tokens), func(s string) bool { return s != token })); n != 1 {
				t.Errorf("want one %q for both reads, got %q", token, tokens)
			}
		})
	}
}

// A heartbeat without tags was read all the same.
func TestReadNoTags(t *testing.T) {
	f := newFakeClouds(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, obj{}) })
	for _, tc := range []struct {
		member member
		env    func(*testing.T, *fakeClouds) map[string]string
	}{{inAWS, irsa}, {inAzure, azureWorkloadIdentity}, {inGCP, gkeWorkloadIdentity}} {
		t.Run(tc.member.provider, func(t *testing.T) {
			inPod(t, tc.env(t, f))
			if got, err := (&clouds{transport: f}).readTags(t.Context(), tc.member); err != nil || len(got) != 0 {
				t.Errorf("want no tags and no error, got %v, %v", got, err)
			}
		})
	}
}

// logged is a logger that keeps what it is told.
type logged struct {
	logging.Logger
	mu    sync.Mutex
	lines []string
}

func (l *logged) Info(msg string, kv ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, msg+" "+fmt.Sprintln(kv...))
}

// Whatever goes wrong, a missing heartbeat included, the peer can't be read, and
// the log says why. Nothing is tried twice.
func TestFailedRead(t *testing.T) {
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	noIdentity := func(env map[string]string) func(*testing.T, *fakeClouds) map[string]string {
		return func(*testing.T, *fakeClouds) map[string]string { return env }
	}
	hangs := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

	cases := map[string]struct {
		member   member
		env      func(*testing.T, *fakeClouds) map[string]string
		api      http.HandlerFunc
		requests int
		cause    string
	}{
		"AWSMissing":         {inAWS, irsa, answer(400, `{"__type":"InvalidResourceId","message":"no such parameter"}`), 1, "InvalidResourceId"},
		"AWSForbidden":       {inAWS, irsa, answer(400, `{"__type":"AccessDeniedException","Message":"not authorized to perform: ssm:ListTagsForResource"}`), 1, "not authorized to perform: ssm:ListTagsForResource"},
		"AWSThrottled":       {inAWS, irsa, answer(400, `{"__type":"ThrottlingException","message":"Rate exceeded"}`), 1, "Rate exceeded"},
		"AWSDown":            {inAWS, irsa, answer(503, ``), 1, "503"},
		"AWSHangs":           {inAWS, irsa, hangs, 1, "deadline exceeded"},
		"AWSNoIdentity":      {inAWS, noIdentity(nil), answer(200, `{}`), 0, "credentials"},
		"AWSWithoutTheTime":  {inAWS, irsa, func(w http.ResponseWriter, _ *http.Request) { ssmTags(w, obj{"other": "1"}) }, 1, "it has no tag time"},
		"AWSTimeIsNoNumber":  {inAWS, irsa, func(w http.ResponseWriter, _ *http.Request) { ssmTags(w, obj{"time": "yesterday"}) }, 1, `its tag time has no time in epoch seconds: "yesterday"`},
		"AzureMissing":       {inAzure, azureWorkloadIdentity, answer(404, `{"error":{"code":"ResourceGroupNotFound","message":"not found"}}`), 1, "ResourceGroupNotFound"},
		"AzureForbidden":     {inAzure, azureWorkloadIdentity, answer(403, `{"error":{"code":"AuthorizationFailed","message":"no"}}`), 1, "AuthorizationFailed"},
		"AzureNotRegistered": {inAzure, azureWorkloadIdentity, answer(409, `{"error":{"code":"MissingSubscriptionRegistration","message":"The subscription is not registered to use namespace 'Microsoft.Resources'."}}`), 1, "MissingSubscriptionRegistration"},
		"AzureDown":          {inAzure, azureWorkloadIdentity, answer(503, ``), 1, "503"},
		"AzureHangs":         {inAzure, azureWorkloadIdentity, hangs, 1, "deadline exceeded"},
		"AzureNoSubscription": {inAzure, noIdentity(map[string]string{"AZURE_TENANT_ID": "tenant"}), answer(200, `{}`), 0,
			"the variable AZURE_SUBSCRIPTION_ID isn't set"},
		"AzureNoIdentity": {inAzure, noIdentity(map[string]string{"AZURE_SUBSCRIPTION_ID": "subscription",
			"AZURE_TOKEN_CREDENTIALS": "WorkloadIdentityCredential"}), answer(200, `{}`), 0, "credential"},
		"GCPMissing":   {inGCP, gkeWorkloadIdentity, answer(404, `{"error":{"code":404,"message":"The specified bucket does not exist."}}`), 1, "404 Not Found: The specified bucket does not exist."},
		"GCPForbidden": {inGCP, gkeWorkloadIdentity, answer(403, `{"error":{"code":403,"message":"no storage.buckets.get access"}}`), 1, "no storage.buckets.get access"},
		"GCPDown":      {inGCP, gkeWorkloadIdentity, answer(503, `<html>`), 1, "503"},
		"GCPBroken":    {inGCP, gkeWorkloadIdentity, answer(200, `{"labels":`), 1, "unexpected EOF"},
		"GCPHangs":     {inGCP, gkeWorkloadIdentity, hangs, 1, "deadline exceeded"},
		"GCPNoIdentity": {inGCP, noIdentity(map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": "/does/not/exist"}), answer(200, `{}`), 0,
			"cannot find Google credentials"},
		"Alibaba": {member{id: "d", provider: "alibaba"}, noIdentity(nil), answer(200, `{}`), 0, "heartbeats in alibaba can't be read"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeClouds(t, tc.api)
			inPod(t, tc.env(t, f))
			log := &logged{Logger: logging.NewNopLogger()}
			d := &directReader{log: log, cloud: &clouds{transport: f}}
			timeout := 20 * time.Second
			if strings.HasSuffix(name, "Hangs") {
				timeout = 300 * time.Millisecond
			}
			start := time.Now()
			got := d.readAll(t.Context(), []member{tc.member}, heartbeatParameters{livenessKey: "time", readTimeout: timeout})
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("it took %s", took)
			}
			if len(got) != 1 || got[0] != nil {
				t.Errorf("want no tags, got %v", got)
			}
			if p := peerOf(tc.member, got[0], heartbeatParameters{livenessKey: "time"}, at(now)); p.readable || p.fresh {
				t.Errorf("want a peer that can't be read, got %+v", p)
			}
			if requests, _ := f.received(); len(requests) != tc.requests {
				t.Errorf("want %d requests, got %q", tc.requests, requests)
			}
			if len(log.lines) != 1 || !strings.Contains(log.lines[0], tc.cause) || !strings.Contains(log.lines[0], "recon-heartbeat-"+tc.member.id) {
				t.Errorf("want one line in the log about recon-heartbeat-%s with %q, got %q", tc.member.id, tc.cause, log.lines)
			}
		})
	}
}

// slowCloud answers after a while, and doesn't care when nobody waits any more.
type slowCloud struct {
	after map[string]time.Duration // by member

	mu              sync.Mutex
	running, atOnce int
}

func (c *slowCloud) readTags(_ context.Context, m member) (map[string]string, error) {
	c.mu.Lock()
	c.running++
	c.atOnce = max(c.atOnce, c.running)
	c.mu.Unlock()
	time.Sleep(c.after[m.id])
	c.mu.Lock()
	c.running--
	c.mu.Unlock()
	if m.id == "broken" {
		return nil, errors.New("broken")
	}
	return map[string]string{"time": "1800000000", tagID: m.id}, nil
}

// The clock in these cases is a fake one, so the times are exact.
func TestTimeLimits(t *testing.T) {
	const timeout = 10 * time.Second
	h := heartbeatParameters{livenessKey: "time", readTimeout: timeout}
	several := func(n int, after time.Duration) ([]member, map[string]time.Duration) {
		var members []member
		times := map[string]time.Duration{}
		for i := range n {
			id := fmt.Sprintf("m%d", i)
			members = append(members, member{id: id})
			times[id] = after
		}
		return members, times
	}

	cases := map[string]struct {
		peers  int
		after  time.Duration
		took   time.Duration
		atOnce int
		read   bool
	}{
		"None":            {peers: 0, took: 0},
		"AtTheSameTime":   {peers: 16, after: 9 * time.Second, took: 9 * time.Second, atOnce: 16, read: true},
		"InTwoRounds":     {peers: 19, after: 9 * time.Second, took: 18 * time.Second, atOnce: 16, read: true},
		"OneHangs":        {peers: 1, after: 15 * time.Second, took: timeout, atOnce: 1},
		"AllOfARoundHang": {peers: 16, after: 15 * time.Second, took: timeout, atOnce: 16},
		// The first ones still wait for their cloud when the last ones start.
		"AllOf19PeersHang": {peers: 19, after: 15 * time.Second, took: 2 * timeout, atOnce: 19},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				members, times := several(tc.peers, tc.after)
				cloud := &slowCloud{after: times}
				start := time.Now()
				got := (&directReader{log: logging.NewNopLogger(), cloud: cloud}).readAll(t.Context(), members, h)
				if took := time.Since(start); took != tc.took {
					t.Errorf("want it to take %s, got %s", tc.took, took)
				}
				for i, m := range members {
					if (got[i][tagID] == m.id) != tc.read {
						t.Errorf("%s: want it read: %t, got %v", m.id, tc.read, got[i])
					}
				}
				synctest.Wait()
				if cloud.atOnce > tc.atOnce {
					t.Errorf("want at most %d reads at once, got %d", tc.atOnce, cloud.atOnce)
				}
				time.Sleep(time.Minute) // the reads that are left behind end
			})
		})
	}

	// One peer that hangs or fails doesn't take the others with it.
	t.Run("TheOthersAreRead", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			members := []member{{id: "a"}, {id: "hangs"}, {id: "broken"}, {id: "b"}}
			cloud := &slowCloud{after: map[string]time.Duration{"a": time.Second, "b": 2 * time.Second, "hangs": time.Minute}}
			got := (&directReader{log: logging.NewNopLogger(), cloud: cloud}).readAll(t.Context(), members, h)
			want := []map[string]string{{"time": "1800000000", tagID: "a"}, nil, nil, {"time": "1800000000", tagID: "b"}}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("tags (-want +got):\n%s", diff)
			}
			time.Sleep(time.Hour)
		})
	})
}
