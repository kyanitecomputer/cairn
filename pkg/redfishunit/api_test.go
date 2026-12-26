// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishunit_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

const (
	givenPassword  = "given by the administrator"
	chosenPassword = "chosen by the operator"

	accountsPath = "/redfish/v1/AccountService/Accounts"
	sessionsPath = "/redfish/v1/SessionService/Sessions"
	managersPath = "/redfish/v1/Managers"
)

// send sends a JSON request to the BMC. Its answer is empty if the connection
// failed.
func (r *webRig) send(method, path, body string, edit func(*http.Request)) (status int, header http.Header, answer map[string]any) {
	req, err := http.NewRequest(method, "https://"+r.https+path, strings.NewReader(body))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Content-Type", "application/json")
	edit(req)
	resp, err := r.client.Do(req)
	if err != nil {
		return 0, nil, nil
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(data, &answer)
	return resp.StatusCode, resp.Header, answer
}

func basic(user, password string) func(*http.Request) {
	return func(r *http.Request) { r.SetBasicAuth(user, password) }
}

func token(t string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("X-Auth-Token", t) }
}

// call calls the API as the page does, with the cookie of a session, and
// returns "ok" or the code of the error, and the answer.
func (r *webRig) call(method, cookie, body string) (string, http.Header, map[string]any) {
	status, header, answer := r.send(http.MethodPost, "/api/connect/schema.v1."+method, body, func(req *http.Request) {
		req.Header.Set("Connect-Protocol-Version", "1")
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
	})
	if status == http.StatusOK {
		return "ok", header, answer
	}
	code, _ := answer["code"].(string)
	return code, header, answer
}

func (r *webRig) login(t *testing.T, user, password string) (cookie string, mustChange bool) {
	t.Helper()
	code, header, answer := r.call("AuthService/Login", "", `{"username":"`+user+`","password":"`+password+`"}`)
	if code != "ok" {
		t.Fatalf("login of %s: %s", user, code)
	}
	cookie, _, _ = strings.Cut(header.Get("Set-Cookie"), ";")
	mustChange, _ = answer["mustChangePassword"].(bool)
	return cookie, mustChange
}

func (r *webRig) change(cookie, from, to string) string {
	code, _, _ := r.call("AuthService/ChangePassword", cookie, `{"currentPassword":"`+from+`","newPassword":"`+to+`"}`)
	return code
}

// redfishLogin opens a Redfish session.
func (r *webRig) redfishLogin(t *testing.T, user, password string) (auth func(*http.Request), uri string) {
	t.Helper()
	status, header, answer := r.send(http.MethodPost, sessionsPath, `{"UserName":"`+user+`","Password":"`+password+`"}`, func(*http.Request) {})
	if status != http.StatusCreated {
		t.Fatalf("Redfish login of %s: %d %v", user, status, answer)
	}
	uri, _ = answer["@odata.id"].(string)
	return token(header.Get("X-Auth-Token")), uri
}

// newOperator returns a BMC with the web UI on, where the administrator made
// the account op.
func newOperator(t *testing.T) *webRig {
	t.Helper()
	r := newWebRig(t, nil)
	run(t, r.unit.WebUI.Run, "on")
	createAdmin(t, r.unit)
	r.expect(t, "both on", want{200, 200, 404, 307})
	body := `{"UserName":"op","Password":"` + givenPassword + `","RoleId":"Administrator"}`
	if status, _, answer := r.send(http.MethodPost, accountsPath, body, basic("admin", testPassword)); status != http.StatusCreated {
		t.Fatalf("create op: %d %v", status, answer)
	}
	return r
}

// refusedByAPI checks that a session may do nothing but what the page needs to
// change the password, whatever the AuthService will offer.
func (r *webRig) refusedByAPI(t *testing.T, cookie, want string) {
	t.Helper()
	methods := v1.File_schema_v1_auth_proto.Services().ByName("AuthService").Methods()
	for i := range methods.Len() {
		name := string(methods.Get(i).Name())
		switch name {
		case "Login", "Logout", "GetCurrentUser", "ChangePassword", "ListOIDCProviders":
			continue
		}
		if code, _, _ := r.call("AuthService/"+name, cookie, "{}"); code != want {
			t.Errorf("%s: %q, want %s", name, code, want)
		}
	}
}

// refusedByRedfish checks that credentials are good for no more than DSP0266
// 13.5.4 lists.
func (r *webRig) refusedByRedfish(t *testing.T, auth func(*http.Request)) {
	t.Helper()
	for _, tt := range []struct{ method, path, body string }{
		{http.MethodGet, managersPath, ""},
		{http.MethodGet, "/redfish/v1/Systems", ""},
		{http.MethodGet, accountsPath, ""},
		{http.MethodGet, accountsPath + "/admin", ""},
		{http.MethodPatch, accountsPath + "/admin", `{"Password":"` + chosenPassword + `"}`},
		{http.MethodPatch, accountsPath + "/op", `{"PasswordChangeRequired":false}`},
		{http.MethodPost, accountsPath, `{"UserName":"x","Password":"` + chosenPassword + `","RoleId":"Administrator"}`},
		{http.MethodGet, sessionsPath, ""},
		{http.MethodPatch, "/redfish/v1/SessionService", `{"SessionTimeout":600}`},
	} {
		status, _, answer := r.send(tt.method, tt.path, tt.body, auth)
		e, _ := answer["error"].(map[string]any)
		if code, _ := e["code"].(string); status != http.StatusForbidden || !strings.HasSuffix(code, ".PasswordChangeRequired") {
			t.Errorf("%s %s: %d %v, want 403 PasswordChangeRequired", tt.method, tt.path, status, answer)
		}
	}
	if status, _, answer := r.send(http.MethodGet, accountsPath+"/op", "", auth); status != http.StatusOK || answer["PasswordChangeRequired"] != true {
		t.Errorf("GET of the own account: %d %v", status, answer)
	}
}

// TestMustChangePassword: who has a password that somebody else set can do
// nothing but change it, over Redfish and the API alike, and has changed it for
// both.
func TestMustChangePassword(t *testing.T) {
	r := newOperator(t)
	cookie, must := r.login(t, "op", givenPassword)
	if !must {
		t.Error("the login does not tell that the password must be changed")
	}
	auth, uri := r.redfishLogin(t, "op", givenPassword)
	r.refusedByAPI(t, cookie, "permission_denied")
	r.refusedByRedfish(t, auth)
	r.refusedByRedfish(t, basic("op", givenPassword))
	if status, _, answer := r.send(http.MethodDelete, uri, "", auth); status != http.StatusNoContent {
		t.Errorf("DELETE of the own session: %d %v", status, answer)
	}

	if code := r.change(cookie, "a wrong password", chosenPassword); code != "permission_denied" {
		t.Errorf("a wrong current password: %s", code)
	}
	if code := r.change(cookie, givenPassword, givenPassword); code != "invalid_argument" {
		t.Errorf("the same password: %s", code)
	}
	r.refusedByAPI(t, cookie, "permission_denied")
	if code := r.change(cookie, givenPassword, chosenPassword); code != "ok" {
		t.Fatalf("change: %s", code)
	}
	r.refusedByAPI(t, cookie, "unimplemented") // Not refused any more.
	if status, _, _ := r.send(http.MethodGet, managersPath, "", basic("op", chosenPassword)); status != http.StatusOK {
		t.Errorf("Redfish with the new password: %d", status)
	}
	if status, _, _ := r.send(http.MethodGet, managersPath, "", basic("op", givenPassword)); status != http.StatusUnauthorized {
		t.Errorf("Redfish with the old password: %d", status)
	}
	if code, _, _ := r.call("AuthService/Logout", cookie, "{}"); code != "ok" {
		t.Errorf("logout: %s", code)
	}
	r.refusedByAPI(t, cookie, "unauthenticated")
	r.refusedByAPI(t, "", "unauthenticated")
}

// TestMustChangeInOpenSessions: the sessions that are open when an
// administrator asks for another password are restricted as well.
func TestMustChangeInOpenSessions(t *testing.T) {
	r := newOperator(t)
	cookie, _ := r.login(t, "op", givenPassword)
	if code := r.change(cookie, givenPassword, chosenPassword); code != "ok" {
		t.Fatalf("change: %s", code)
	}
	auth, _ := r.redfishLogin(t, "op", chosenPassword)
	// Known from now on, so that no request needs a check of the password.
	if status, _, _ := r.send(http.MethodGet, managersPath, "", basic("op", chosenPassword)); status != http.StatusOK {
		t.Fatalf("before: %d", status)
	}

	if status, _, answer := r.send(http.MethodPatch, accountsPath+"/op", `{"PasswordChangeRequired":true}`, basic("admin", testPassword)); status != http.StatusOK {
		t.Fatalf("PasswordChangeRequired: %d %v", status, answer)
	}
	if code, _, answer := r.call("AuthService/GetCurrentUser", cookie, "{}"); code != "ok" || answer["mustChangePassword"] != true {
		t.Errorf("GetCurrentUser: %s %v", code, answer)
	}
	r.refusedByAPI(t, cookie, "permission_denied")
	r.refusedByRedfish(t, auth)
	r.refusedByRedfish(t, basic("op", chosenPassword))

	const next = "chosen by the operator again"
	action := accountsPath + "/op/Actions/ManagerAccount.ChangePassword"
	if status, _, answer := r.send(http.MethodPost, action, `{"SessionAccountPassword":"`+chosenPassword+`","NewPassword":"`+next+`"}`, auth); status/100 != 2 {
		t.Fatalf("ChangePassword over Redfish: %d %v", status, answer)
	}
	if status, _, _ := r.send(http.MethodGet, managersPath, "", auth); status != http.StatusOK {
		t.Errorf("the session that changed the password: %d", status)
	}
	if code, _, _ := r.call("AuthService/GetCurrentUser", cookie, "{}"); code != "unauthenticated" {
		t.Errorf("the other session: %s", code)
	}
	if _, must := r.login(t, "op", next); must {
		t.Error("the password must be changed again")
	}
}

// TestAPIStates: the API needs the web UI and not Redfish.
func TestAPIStates(t *testing.T) {
	r := newOperator(t)
	run(t, r.unit.Toggle.Run, "off")
	r.expect(t, "Redfish off", want{200, 404, 404, 307})
	cookie, must := r.login(t, "op", givenPassword)
	if !must {
		t.Error("the login does not tell that the password must be changed")
	}
	if code := r.change(cookie, givenPassword, chosenPassword); code != "ok" {
		t.Errorf("change: %s", code)
	}
	if code, _, answer := r.call("AuthService/GetCurrentUser", cookie, "{}"); code != "ok" || answer["mustChangePassword"] == true {
		t.Errorf("GetCurrentUser: %s %v", code, answer)
	}
	if code, _, _ := r.call("SettingsService/GetSettings", cookie, "{}"); code != "unimplemented" {
		t.Errorf("a service that the device does not have: %q", code)
	}

	run(t, r.unit.WebUI.Run, "off")
	r.expect(t, "both off", want{})
	run(t, r.unit.Toggle.Run, "on")
	r.expect(t, "web UI off", want{401, 200, 401, 0})
	for _, method := range []string{"Login", "GetCurrentUser", "ChangePassword"} {
		body := `{"username":"op","password":"` + chosenPassword + `"}`
		status, header, _ := r.send(http.MethodPost, "/api/connect/schema.v1.AuthService/"+method, body, func(req *http.Request) {
			req.Header.Set("Connect-Protocol-Version", "1")
			req.Header.Set("Cookie", cookie)
		})
		if status != http.StatusUnauthorized || header.Get("Set-Cookie") != "" {
			t.Errorf("%s with the web UI off: %d", method, status)
		}
	}
	// The cookie is no credential of Redfish, on whatever path.
	if status, _, _ := r.send(http.MethodGet, managersPath, "", func(req *http.Request) { req.Header.Set("Cookie", cookie) }); status != http.StatusUnauthorized {
		t.Errorf("Redfish with the cookie: %d", status)
	}
}
