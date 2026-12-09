/*
Copyright © 2021 Upvest GmbH <support@upvest.co>

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package tunnels

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeAPI accepts only the last token it issued, until expire() is called.
type fakeAPI struct {
	mu         sync.Mutex
	issued     int
	valid      string
	authFails  bool
	authScopes []string
	calls      map[string]int
	bodies     []string
}

func (f *fakeAPI) expire() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.valid = ""
}

func (f *fakeAPI) failAuth() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.authFails = true
}

func (f *fakeAPI) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

func (f *fakeAPI) snapshot() (scopes, bodies []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.authScopes...), append([]string(nil), f.bodies...)
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/auth/token" {
		f.calls["auth"]++
		_ = r.ParseForm()
		f.authScopes = append(f.authScopes, r.PostForm.Get("scope"))
		if f.authFails {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.issued++
		f.valid = fmt.Sprintf("token-%d", f.issued)
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": f.valid})
		return
	}
	f.calls[r.Method]++
	if f.valid == "" || r.Header.Get("Authorization") != "Bearer "+f.valid {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPost:
		body, _ := io.ReadAll(r.Body)
		f.bodies = append(f.bodies, string(body))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"wh-1"}`))
	}
}

func newFakeAPI(t *testing.T) (*fakeAPI, ApiClient) {
	t.Helper()
	f := &fakeAPI{calls: map[string]int{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := NewClient(srv.URL, UserCredentials{ClientID: "client", ClientSecret: "secret"}, time.Second)
	require.NoError(t, c.Authorise(context.Background(), requiredScopes))
	return f, c
}

func TestApiClient_ValidTokenIsNotRefreshed(t *testing.T) {
	f, c := newFakeAPI(t)

	require.NoError(t, c.DeleteWebhook(context.Background(), "wh-1"))

	require.Equal(t, 1, f.count("auth"))
	require.Equal(t, 1, f.count(http.MethodDelete))
}

// The listen session deletes its webhook when it ends. If that is more than 30 minutes after the start, the token has
// expired and the webhook must still be deleted.
func TestApiClient_ExpiredTokenIsRefreshedAndTheRequestRepeated(t *testing.T) {
	f, c := newFakeAPI(t)
	f.expire()

	require.NoError(t, c.DeleteWebhook(context.Background(), "wh-1"))

	require.Equal(t, 2, f.count("auth"))
	scopes, _ := f.snapshot()
	require.Equal(t, []string{requiredScopes, requiredScopes}, scopes)
	require.Equal(t, 2, f.count(http.MethodDelete))
}

func TestApiClient_RepeatedRequestSendsTheBodyAgain(t *testing.T) {
	f, c := newFakeAPI(t)
	f.expire()

	id, err := c.CreateWebhook(context.Background(), WebhookRequest{Title: "listen", Url: "https://example.com", Type: []string{"ALL"}})

	require.NoError(t, err)
	require.Equal(t, "wh-1", id)
	require.Equal(t, 2, f.count(http.MethodPost))
	_, bodies := f.snapshot()
	require.Len(t, bodies, 1)
	require.Contains(t, bodies[0], `"title":"listen"`)
}

func TestApiClient_FailedRefreshFailsTheRequest(t *testing.T) {
	f, c := newFakeAPI(t)
	f.expire()
	f.failAuth()

	err := c.DeleteWebhook(context.Background(), "wh-1")

	require.ErrorContains(t, err, "refresh access token")
	require.Equal(t, 1, f.count(http.MethodDelete))
}
