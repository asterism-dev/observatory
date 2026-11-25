package api

import (
	"context"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/proto"
	"github.com/asterism-dev/observatory/internal/store"
)

func vmsPath(acc uuid.UUID) string { return "/api/accounts/" + acc.String() + "/vms" }

type vmJSONTest struct {
	ID, Name, State, Power           string
	ImageRef, ImageSource, AccountID string
	CreatedBy                        struct{ ID, Name string }
	Node                             struct{ ID, Name string }
	CanPower, CanDelete              bool
	CanSnapshot, CanRestore, CanFork bool
}

func vmBody(name, node string) string {
	return `{"name":"` + name + `","nodeId":"` + node + `","cpus":1,"memoryMB":512,"diskGB":10}`
}

func userOwner() string { return `{"kind":"user"}` }

func teamOwner(team uuid.UUID) string { return `{"kind":"team","teamId":"` + team.String() + `"}` }

type nodeRefTest struct {
	ID, Name string
	Online   bool
}

func (e *env) createVM(tok string, acc uuid.UUID, body string) vmJSONTest {
	e.t.Helper()
	rec := e.send("POST", vmsPath(acc), tok, body)
	if rec.Code != 201 {
		e.t.Fatalf("create vm %s: %d %s", body, rec.Code, rec.Body.String())
	}
	var got vmJSONTest
	decode(e.t, rec, &got)
	return got
}

type vmListTest struct {
	VMs       []vmJSONTest
	CanCreate bool
	Nodes     []nodeRefTest
}

func (e *env) listVMs(tok string, acc uuid.UUID) vmListTest {
	e.t.Helper()
	rec := e.do("GET", vmsPath(acc), tok)
	if rec.Code != 200 {
		e.t.Fatalf("list vms: %d %s", rec.Code, rec.Body.String())
	}
	for _, leak := range []string{"env", "sshPublicKeys", "Env", "SSHPublicKeys"} {
		if strings.Contains(rec.Body.String(), `"`+leak+`"`) {
			e.t.Fatalf("list leaks %s: %s", leak, rec.Body.String())
		}
	}
	var got vmListTest
	decode(e.t, rec, &got)
	return got
}

func TestVMCreateLimitsAndValidation(t *testing.T) {
	e := newEnv(t)
	alice, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	acc := e.orgAccount(org)
	node := e.enrolledNode(tok, org, "n1")

	for _, body := range []string{
		vmBody("Bad", node),
		vmBody("-x", node),
		vmBody("x-", node),
		`{"name":"a","nodeId":"` + node + `","cpus":0,"memoryMB":512,"diskGB":10}`,
		`{"name":"a","nodeId":"` + node + `","cpus":33,"memoryMB":512,"diskGB":10}`,
		`{"name":"a","nodeId":"` + node + `","cpus":1,"memoryMB":511,"diskGB":10}`,
		`{"name":"a","nodeId":"` + node + `","cpus":1,"memoryMB":512,"diskGB":2049}`,
		`{"name":"a","nodeId":"` + node + `","cpus":1,"memoryMB":512,"diskGB":9}`,
	} {
		if rec := e.send("POST", vmsPath(acc), tok, body); rec.Code != 400 {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if rec := e.send("POST", vmsPath(acc), tok, vmBody("a", uuid.NewString())); rec.Code != 404 {
		t.Errorf("unknown node: %d", rec.Code)
	}
	pending := e.createNode(tok, org, "pending").Node.ID
	if rec := e.send("POST", vmsPath(acc), tok, vmBody("a", pending)); rec.Code != 409 || !strings.Contains(rec.Body.String(), "node not enrolled") {
		t.Errorf("pending node: %d %s", rec.Code, rec.Body.String())
	}
	if list := e.listVMs(tok, acc); len(list.Nodes) != 1 || list.Nodes[0].ID != node || !list.CanCreate {
		t.Errorf("creatable nodes: %+v", list)
	}

	if rec := e.send("PUT", "/api/orgs/"+org.String()+"/limits/account:"+acc.String(), tok, `{"vmCount":1}`); rec.Code != 204 {
		t.Fatalf("set limit: %d %s", rec.Code, rec.Body.String())
	}
	v := e.createVM(tok, acc, vmBody("one", node))
	if v.AccountID != acc.String() || v.CreatedBy.ID != alice.ID.String() || v.CreatedBy.Name != "alice" || v.Node.Name != "n1" || v.State != "pending" || !v.CanPower || !v.CanDelete {
		t.Fatalf("%+v", v)
	}
	rec := e.send("POST", vmsPath(acc), tok, vmBody("two", node))
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "limit exceeded") {
		t.Fatalf("over limit: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", vmsPath(acc), tok, vmBody("one", node)); rec.Code != 409 {
		t.Fatalf("duplicate name: %d", rec.Code)
	}

	es := e.audit("vm:create")
	if len(es) != 1 || es[0].Resource != "obs:compute:"+acc.String()+":vm/"+v.ID {
		t.Fatalf("audit: %+v", es)
	}
	var keys []string
	for k := range es[0].Details {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"cpus", "diskGB", "memoryMB", "name", "node"}) {
		t.Fatalf("audit details: %v", es[0].Details)
	}
}

func TestVMAccountRoles(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	dave, daveTok := e.user("dave")
	org := e.createOrg(ownerTok, "Acme")
	for _, u := range []store.User{bob, carol, dave} {
		e.addMember(org, u, store.RoleMember)
	}
	core := e.newAccount(org, "core")
	e.bindAccount(core, bob, "viewer")
	e.bindAccount(core, carol, "member")
	node := e.enrolledNode(ownerTok, org, "n1")
	e.moveNode(node, core)

	if rec := e.send("POST", vmsPath(core), bobTok, vmBody("t1", node)); rec.Code != 403 {
		t.Fatalf("viewer create: %d", rec.Code)
	}
	v := e.createVM(carolTok, core, vmBody("t1", node))
	if v.CreatedBy.Name != "carol" || !v.CanPower || !v.CanDelete || !v.CanSnapshot || !v.CanRestore || !v.CanFork {
		t.Fatalf("member flags: %+v", v)
	}
	bobList := e.listVMs(bobTok, core)
	if len(bobList.VMs) != 1 || bobList.CanCreate || len(bobList.Nodes) != 0 {
		t.Fatalf("viewer list: %+v", bobList)
	}
	if b := bobList.VMs[0]; b.CanPower || b.CanDelete || b.CanSnapshot || b.CanRestore || b.CanFork {
		t.Fatalf("viewer flags: %+v", b)
	}
	if carolList := e.listVMs(carolTok, core); !carolList.CanCreate || len(carolList.Nodes) != 1 || carolList.Nodes[0].ID != node {
		t.Fatalf("member list: %+v", carolList)
	}
	if rec := e.do("GET", vmsPath(core), daveTok); rec.Code != 404 {
		t.Fatalf("unbound member list: %d", rec.Code)
	}

	if rec := e.do("POST", vmsPath(core)+"/"+v.ID+"/shutdown", bobTok); rec.Code != 403 {
		t.Fatalf("viewer power: %d", rec.Code)
	}
	if rec := e.do("DELETE", vmsPath(core)+"/"+v.ID, bobTok); rec.Code != 403 {
		t.Fatalf("viewer delete: %d", rec.Code)
	}
	if es := e.audit("compute:vm:delete"); len(es) != 1 || es[0].Result != store.ResultDenied {
		t.Fatalf("denied audit: %+v", es)
	}
	if rec := e.do("POST", vmsPath(core)+"/"+v.ID+"/shutdown", carolTok); rec.Code != 200 {
		t.Fatalf("member power: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("DELETE", vmsPath(core)+"/"+v.ID, carolTok); rec.Code != 204 {
		t.Fatalf("member delete: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit("vm:delete"); len(es) == 0 || es[0].Result != store.ResultAllowed {
		t.Fatalf("delete audit: %+v", es)
	}
}

func TestVMPowerAndVisibility(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	e.addMember(org, bob, store.RoleMember)
	e.addMember(org, carol, store.RoleMember)
	e.bindAccount(acc, bob, "member")
	node := e.enrolledNode(ownerTok, org, "n1")
	v := e.createVM(bobTok, acc, vmBody("bobs", node))

	if rec := e.do("GET", vmsPath(acc), carolTok); rec.Code != 404 {
		t.Fatalf("carol list: %d", rec.Code)
	}
	if got := e.listVMs(bobTok, acc).VMs; len(got) != 1 || !got[0].CanSnapshot || !got[0].CanRestore || !got[0].CanFork {
		t.Fatalf("creator snapshot flags: %+v", got)
	}
	dan, danTok := e.user("dan")
	e.addMember(org, dan, store.RoleAdmin)
	if got := e.listVMs(danTok, acc).VMs; len(got) != 1 || !got[0].CanSnapshot || !got[0].CanRestore || !got[0].CanFork {
		t.Fatalf("org admin snapshot flags: %+v", got)
	}
	if rec := e.do("GET", vmsPath(acc)+"/"+v.ID, carolTok); rec.Code != 404 {
		t.Fatalf("carol get: %d", rec.Code)
	}
	if rec := e.do("POST", vmsPath(acc)+"/"+v.ID+"/stop", carolTok); rec.Code != 404 {
		t.Fatalf("carol power: %d", rec.Code)
	}

	for _, c := range []struct{ action, power, mode string }{
		{"start", "running", ""}, {"shutdown", "stopped", "graceful"}, {"stop", "stopped", "hard"},
	} {
		rec := e.do("POST", vmsPath(acc)+"/"+v.ID+"/"+c.action, ownerTok)
		if rec.Code != 200 {
			t.Fatalf("admin %s: %d %s", c.action, rec.Code, rec.Body.String())
		}
		var got vmJSONTest
		decode(t, rec, &got)
		if got.Power != c.power {
			t.Fatalf("%s: %+v", c.action, got)
		}
		es := e.audit("vm:power")
		if es[0].Details["power"] != c.power || (c.mode != "" && es[0].Details["stopMode"] != c.mode) {
			t.Fatalf("%s audit: %+v", c.action, es[0].Details)
		}
	}
	rec := e.do("GET", vmsPath(acc)+"/"+v.ID, bobTok)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "sshPublicKeys") || strings.Contains(rec.Body.String(), `"env"`) {
		t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
	}
	if got := e.listVMs(ownerTok, acc).VMs; len(got) != 1 || !got[0].CanDelete {
		t.Fatalf("admin list: %+v", got)
	}
}

func TestPowerPauseHibernateResume(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	v := e.createVM(tok, e.orgAccount(org), vmBody("a", e.enrolledNode(tok, org, "n1")))
	for _, c := range []struct{ action, power string }{
		{"pause", "paused"}, {"hibernate", "hibernated"}, {"pause", "paused"}, {"resume", "running"},
		{"hibernate", "hibernated"}, {"resume", "running"},
	} {
		rec := e.do("POST", vmsPath(e.orgAccount(org))+"/"+v.ID+"/"+c.action, tok)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", c.action, rec.Code, rec.Body.String())
		}
		var got vmJSONTest
		decode(t, rec, &got)
		if got.Power != c.power {
			t.Fatalf("%s: %+v", c.action, got)
		}
		if d := e.audit("vm:power")[0].Details; d["action"] != c.action || d["power"] != c.power {
			t.Fatalf("%s audit: %+v", c.action, d)
		}
	}
}

func TestPauseStoppedVM(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	v := e.createVM(tok, e.orgAccount(org), vmBody("a", e.enrolledNode(tok, org, "n1")))
	if rec := e.do("POST", vmsPath(e.orgAccount(org))+"/"+v.ID+"/stop", tok); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	for _, action := range []string{"pause", "hibernate"} {
		if rec := e.do("POST", vmsPath(e.orgAccount(org))+"/"+v.ID+"/"+action, tok); rec.Code != 409 {
			t.Fatalf("%s stopped VM: %d %s", action, rec.Code, rec.Body.String())
		}
	}
}

func TestPausePermission(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, bob, store.RoleMember)
	core, other := e.newAccount(org, "core"), e.newAccount(org, "other")
	e.bindAccount(other, bob, "member")
	node := e.enrolledNode(ownerTok, org, "n1")
	e.moveNode(node, core)
	v := e.createVM(ownerTok, core, vmBody("t1", node))
	if rec := e.do("POST", vmsPath(core)+"/"+v.ID+"/pause", bobTok); rec.Code != 404 {
		t.Fatalf("other account pause: %d", rec.Code)
	}
	if rec := e.do("POST", vmsPath(other)+"/"+v.ID+"/pause", bobTok); rec.Code != 404 {
		t.Fatalf("pause via own account path: %d", rec.Code)
	}
	e.bindAccount(core, bob, "member")
	if rec := e.do("POST", vmsPath(core)+"/"+v.ID+"/pause", bobTok); rec.Code != 200 {
		t.Fatalf("owning account pause: %d %s", rec.Code, rec.Body.String())
	}
}

func TestValidateVMDisks(t *testing.T) {
	disk := func(path string) store.VMDisk { return store.VMDisk{DiskID: uuid.New(), MountPath: path} }
	for path, ok := range map[string]bool{
		"/data": true, "/home/dev/work": true, "/var/data": true, "/var/lib/foo": true,
		"/": false, "/data/": false, "/a/../b": false, "/etc": false, "/etc/x": false, "/home/dev": false,
		"/home/dev/.ssh/k": false, "/var": false, "/var/lib/cloud/x": false, "data": false, "": false, "/a b": false,
	} {
		if err := validateVMDisks([]store.VMDisk{disk(path)}); (err == nil) != ok {
			t.Errorf("%q: %v", path, err)
		}
	}
	var nine []store.VMDisk
	for i := 0; i < 9; i++ {
		nine = append(nine, disk("/d"+strconv.Itoa(i)))
	}
	if validateVMDisks(nine[:8]) != nil || validateVMDisks(nine) == nil {
		t.Error("limit of 8")
	}
	if validateVMDisks([]store.VMDisk{disk("/a"), disk("/a")}) == nil {
		t.Error("duplicate path")
	}
	if validateVMDisks([]store.VMDisk{disk("/data/x"), disk("/data")}) == nil {
		t.Error("nested path")
	}
	if validateVMDisks([]store.VMDisk{disk("/data"), disk("/data2")}) != nil {
		t.Error("sibling path with a common prefix")
	}
	d := disk("/a")
	if validateVMDisks([]store.VMDisk{d, {DiskID: d.DiskID, MountPath: "/b"}}) == nil {
		t.Error("duplicate disk")
	}
}

type vmDisksTest struct {
	Disks []struct {
		ID, Name, MountPath, State, Error string
		SizeGB                            int
	}
	CanDisks bool
}

func (e *env) setVMDisks(tok string, org uuid.UUID, vm string, restart bool, disks ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	items := []string{}
	for i, d := range disks {
		items = append(items, `{"diskId":"`+d+`","mountPath":"/d`+strconv.Itoa(i)+`"}`)
	}
	return e.send("PUT", vmsPath(e.orgAccount(org))+"/"+vm+"/disks", tok, `{"disks":[`+strings.Join(items, ",")+`],"restartAllowed":`+strconv.FormatBool(restart)+`}`)
}

func (e *env) stopVM(tok string, org uuid.UUID, vm string) {
	e.t.Helper()
	if rec := e.do("POST", vmsPath(e.orgAccount(org))+"/"+vm+"/stop", tok); rec.Code != 200 {
		e.t.Fatalf("stop: %d", rec.Code)
	}
}

func TestSetVMDisksAPI(t *testing.T) {
	e := newEnv(t)
	alice, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	team := e.createTeam(tok, org, "core")
	e.makeTeamAdmin(tok, org, team, alice)
	d := e.createDisk(tok, org, diskBody("data", userOwner(), 1))
	td := e.createDisk(tok, org, diskBody("shared", teamOwner(team), 1))
	v := e.createVM(tok, e.orgAccount(org), vmBody("dev", node))
	e.stopVM(tok, org, v.ID)

	rec := e.setVMDisks(tok, org, v.ID, false, d.ID)
	var got vmDisksTest
	decode(t, rec, &got)
	if rec.Code != 200 || len(got.Disks) != 1 || got.Disks[0].MountPath != "/d0" || got.Disks[0].Name != "data" || got.Disks[0].SizeGB != 1 || !got.CanDisks {
		t.Fatalf("attach: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit("vm:disks"); len(es) != 1 || es[0].Details["name"] != "dev" || es[0].Details["disks"].([]any)[0] != "data:/d0" {
		t.Fatalf("audit: %+v", es)
	}
	if rec := e.setVMDisks(tok, org, v.ID, false, d.ID); rec.Code != 200 || len(e.audit("vm:disks")) != 1 {
		t.Fatalf("same list: %d", rec.Code)
	}
	if rec := e.setVMDisks(tok, org, v.ID, false, d.ID, td.ID); rec.Code != 409 {
		t.Fatalf("team disk on user VM: %d", rec.Code)
	}
	if rec := e.send("PUT", vmsPath(e.orgAccount(org))+"/"+v.ID+"/disks", tok, `{"disks":[{"diskId":"`+d.ID+`","mountPath":"/etc"}]}`); rec.Code != 400 {
		t.Fatalf("reserved path: %d", rec.Code)
	}
	if rec := e.setVMDisks(tok, org, v.ID, false, uuid.NewString()); rec.Code != 404 {
		t.Fatalf("unknown disk: %d", rec.Code)
	}
	if rec := e.do("POST", vmsPath(e.orgAccount(org))+"/"+v.ID+"/start", tok); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	if rec := e.setVMDisks(tok, org, v.ID, false); rec.Code != 409 {
		t.Fatalf("running without flag: %d", rec.Code)
	}
	if rec := e.setVMDisks(tok, org, v.ID, true); rec.Code != 200 {
		t.Fatalf("detach: %d", rec.Code)
	}
}

func TestSetVMDisksMissingDisk(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	d := e.createDisk(tok, org, diskBody("data", userOwner(), 1))
	v := e.createVM(tok, e.orgAccount(org), vmBody("dev", node))
	e.markReady()
	if err := e.disks.SetStatus(context.Background(), statusWithFiles()); err != nil {
		t.Fatal(err)
	}
	if rec := e.setVMDisks(tok, org, v.ID, false, d.ID); rec.Code != 409 || !strings.Contains(rec.Body.String(), "missing from storage") {
		t.Fatalf("missing disk: %d %s", rec.Code, rec.Body.String())
	}
}

func TestVMDisksAuthorizationDenied(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	admin, adminTok := e.user("dave")
	org := e.createOrg(ownerTok, "Acme")
	for u, r := range map[store.User]store.Role{bob: store.RoleMember, carol: store.RoleMember, admin: store.RoleAdmin} {
		e.addMember(org, u, r)
	}
	e.bindAccount(e.orgAccount(org), bob, "member")
	e.bindAccount(e.orgAccount(org), carol, "viewer")
	node := e.enrolledNode(ownerTok, org, "n1")
	bobDisk := e.createDisk(bobTok, org, diskBody("data", userOwner(), 1))
	bobVM := e.createVM(bobTok, e.orgAccount(org), vmBody("bobvm", node))
	adminVM := e.createVM(adminTok, e.orgAccount(org), vmBody("adminvm", node))
	e.stopVM(bobTok, org, bobVM.ID)
	e.stopVM(adminTok, org, adminVM.ID)

	before := e.deniedRows("compute:vm:disks")
	if rec := e.setVMDisks(carolTok, org, bobVM.ID, true); rec.Code != 403 || e.deniedRows("compute:vm:disks") != before+1 {
		t.Fatalf("other member on vm: %d", rec.Code)
	}
	if rec := e.setVMDisks(carolTok, org, uuid.NewString(), true); rec.Code != 404 {
		t.Fatalf("unknown vm: %d", rec.Code)
	}
	before = e.deniedRows("disk:use")
	if rec := e.setVMDisks(adminTok, org, adminVM.ID, true, bobDisk.ID); rec.Code != 403 || e.deniedRows("disk:use") != before+1 {
		t.Fatalf("admin attaches member disk: %d", rec.Code)
	}
	if d := e.listDisks(bobTok, org)[0]; d.Attachment != nil {
		t.Fatalf("attached despite denial: %+v", d)
	}
	if rec := e.setVMDisks(bobTok, org, bobVM.ID, false, bobDisk.ID); rec.Code != 200 {
		t.Fatalf("owner attach: %d", rec.Code)
	}
	if rec := e.setVMDisks(adminTok, org, bobVM.ID, false); rec.Code != 200 {
		t.Fatalf("admin detach: %d", rec.Code)
	}
	if es := e.audit("vm:disks"); es[0].Result != store.ResultAllowed || len(es[0].Details["disks"].([]any)) != 0 {
		t.Fatalf("detach audit: %+v", es)
	}
}

func TestVMDiskErrorShown(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	d := e.createDisk(tok, org, diskBody("data", userOwner(), 1))
	v := e.createVM(tok, e.orgAccount(org), vmBody("dev", node))
	e.stopVM(tok, org, v.ID)
	if rec := e.setVMDisks(tok, org, v.ID, false, d.ID); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	e.api.diskErrors = func(vm uuid.UUID) map[string]string {
		if vm.String() == v.ID {
			return map[string]string{d.ID: "NBD connection lost"}
		}
		return nil
	}
	var got vmDisksTest
	decode(t, e.do("GET", vmsPath(e.orgAccount(org))+"/"+v.ID, tok), &got)
	if len(got.Disks) != 1 || got.Disks[0].Error != "NBD connection lost" || got.Disks[0].State != "creating" {
		t.Fatalf("%+v", got)
	}
}

func TestAutoSuspendValidation(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	v := e.createVM(tok, e.orgAccount(org), vmBody("a", e.enrolledNode(tok, org, "n1")))
	for minutes, code := range map[int]int{3: 400, 0: 200, 5: 200, 1440: 200, 1441: 400} {
		rec := e.send("PUT", vmsPath(e.orgAccount(org))+"/"+v.ID+"/auto-suspend", tok, `{"minutes":`+strconv.Itoa(minutes)+`}`)
		if rec.Code != code {
			t.Fatalf("minutes %d: %d %s", minutes, rec.Code, rec.Body.String())
		}
		if code == 200 {
			var got struct{ AutoSuspendMinutes int }
			decode(t, rec, &got)
			if got.AutoSuspendMinutes != minutes {
				t.Fatalf("minutes %d: %+v", minutes, got)
			}
			if d := e.audit("vm:power")[0].Details; d["autoSuspendMinutes"] != float64(minutes) {
				t.Fatalf("audit: %+v", d)
			}
		}
	}
}

func TestAutoSuspendPermission(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(e.orgAccount(org), bob, "viewer")
	v := e.createVM(ownerTok, e.orgAccount(org), vmBody("a", e.enrolledNode(ownerTok, org, "n1")))
	if rec := e.send("PUT", vmsPath(e.orgAccount(org))+"/"+v.ID+"/auto-suspend", bobTok, `{"minutes":15}`); rec.Code != 403 {
		t.Fatalf("no vm:power: %d", rec.Code)
	}
}

func TestStartWakesSuspended(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	v := e.createVM(tok, e.orgAccount(org), vmBody("a", e.enrolledNode(tok, org, "n1")))
	vid, node := uuid.MustParse(v.ID), uuid.MustParse(v.Node.ID)
	for i, action := range []string{"start", "resume"} {
		if err := e.store.SetVMStatus(context.Background(), node, proto.VMStatus{ID: v.ID, State: proto.StateSuspended}); err != nil {
			t.Fatal(err)
		}
		if rec := e.do("POST", vmsPath(e.orgAccount(org))+"/"+v.ID+"/"+action, tok); rec.Code != 200 {
			t.Fatalf("%s: %d %s", action, rec.Code, rec.Body.String())
		}
		got, err := e.store.VM(context.Background(), org, vid)
		if err != nil || got.WakeSeq != uint64(i+1) {
			t.Fatalf("%s: wake_seq %d %v", action, got.WakeSeq, err)
		}
	}
	if err := e.store.SetVMStatus(context.Background(), node, proto.VMStatus{ID: v.ID, State: proto.StateRunning}); err != nil {
		t.Fatal(err)
	}
	if rec := e.do("POST", vmsPath(e.orgAccount(org))+"/"+v.ID+"/start", tok); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	if got, _ := e.store.VM(context.Background(), org, vid); got.WakeSeq != 2 {
		t.Fatalf("running start must not bump wake_seq: %d", got.WakeSeq)
	}
}

func TestVMJSONImage(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	vm := e.createVM(tok, e.orgAccount(org), vmBody("a", node))
	nodeID, _ := uuid.Parse(node)
	id, _ := uuid.Parse(vm.ID)
	if err := e.store.SetVMStatus(context.Background(), nodeID, proto.VMStatus{ID: vm.ID, State: proto.StateRunning, Image: "v1"}); err != nil {
		t.Fatal(err)
	}
	var got struct{ Image string }
	decode(t, e.do("GET", vmsPath(e.orgAccount(org))+"/"+id.String(), tok), &got)
	if got.Image != "v1" {
		t.Fatalf("image %q", got.Image)
	}
}

func TestVMJSONLegacyRuntime(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	vm := e.createVM(tok, e.orgAccount(org), vmBody("a", node))
	legacy := func() bool {
		var got struct{ LegacyRuntime bool }
		decode(t, e.do("GET", vmsPath(e.orgAccount(org))+"/"+vm.ID, tok), &got)
		return got.LegacyRuntime
	}
	if legacy() {
		t.Fatal("new VM reported as legacy")
	}
	if _, err := e.pool.Exec(context.Background(), "UPDATE vms SET legacy_runtime = true WHERE id = $1", vm.ID); err != nil {
		t.Fatal(err)
	}
	if !legacy() {
		t.Fatal("legacy flag not reported")
	}
}

func TestStartLegacyVMConflict(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	vm := e.createVM(tok, e.orgAccount(org), vmBody("a", node))
	if _, err := e.pool.Exec(context.Background(), "UPDATE vms SET legacy_runtime = true WHERE id = $1", vm.ID); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"start", "resume"} {
		rec := e.send("POST", vmsPath(e.orgAccount(org))+"/"+vm.ID+"/"+action, tok, "")
		if rec.Code != 409 || !strings.Contains(rec.Body.String(), "created with the old guest runtime; recreate this VM") {
			t.Fatalf("%s: %d %s", action, rec.Code, rec.Body)
		}
	}
	if rec := e.send("POST", vmsPath(e.orgAccount(org))+"/"+vm.ID+"/stop", tok, ""); rec.Code != 200 {
		t.Fatalf("stop: %d", rec.Code)
	}
}

func TestCreateVMDiskMinimum(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	body := func(gb string) string {
		return `{"name":"a","nodeId":"` + node + `","cpus":1,"memoryMB":512,"diskGB":` + gb + `}`
	}
	if rec := e.send("POST", vmsPath(e.orgAccount(org)), tok, body("9")); rec.Code != 400 {
		t.Fatalf("9 GB: %d", rec.Code)
	}
	if rec := e.send("POST", vmsPath(e.orgAccount(org)), tok, body("10")); rec.Code != 201 {
		t.Fatalf("10 GB: %d %s", rec.Code, rec.Body.String())
	}
}

func imageVMBody(name, node, image string) string {
	return strings.TrimSuffix(vmBody(name, node), "}") + `,"image":"` + image + `"}`
}

func (e *env) vmImage(org uuid.UUID, id string) store.VM {
	e.t.Helper()
	v, err := e.store.VM(context.Background(), org, uuid.MustParse(id))
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func TestCreateVMWithImageRef(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	img := e.createImage(tok, org, `{"name":"base","scope":"org"}`)
	d := e.addVersion(img, 1, "latest", "v1")

	got := e.createVM(tok, e.orgAccount(org), imageVMBody("a", node, "base:v1"))
	v := e.vmImage(org, got.ID)
	if got.ImageRef != "base:v1" || got.ImageSource != "explicit" || v.ImageRef != "base:v1" || v.ImageDigest != d || v.ImageID == nil || *v.ImageID != img {
		t.Fatalf("json %+v, stored %+v", got, v)
	}

	got = e.createVM(tok, e.orgAccount(org), imageVMBody("b", node, "observatory/standard"))
	if v = e.vmImage(org, got.ID); v.ImageRef != "observatory/standard" || v.ImageDigest != "" || v.ImageID != nil || got.ImageSource != "platform" {
		t.Fatalf("platform: %+v %+v", got, v)
	}

	for _, ref := range []string{"nope", "base:missing", "observatory/standard:v1"} {
		if rec := e.send("POST", vmsPath(e.orgAccount(org)), tok, imageVMBody("c", node, ref)); rec.Code != 422 {
			t.Fatalf("%s: %d %s", ref, rec.Code, rec.Body.String())
		}
	}
}

func TestCreateVMUsesUserDefault(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	orgImg := e.createImage(tok, org, `{"name":"base","scope":"org"}`)
	e.addVersion(orgImg, 1, "latest")
	mine := e.createImage(tok, org, `{"name":"mine","scope":"user"}`)
	d := e.addVersion(mine, 2, "latest")
	defaults := "/api/orgs/" + org.String() + "/image-defaults/"
	if rec := e.send("PUT", defaults+"org", tok, `{"ref":"base"}`); rec.Code != 204 {
		t.Fatal(rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", defaults+"user", tok, `{"ref":"mine"}`); rec.Code != 204 {
		t.Fatal(rec.Code, rec.Body.String())
	}
	got := e.createVM(tok, e.orgAccount(org), vmBody("a", node))
	v := e.vmImage(org, got.ID)
	if got.ImageSource != "user-default" || v.ImageRef != "me/mine@"+d || v.ImageDigest != d || v.ImageID == nil || *v.ImageID != mine {
		t.Fatalf("json %+v, stored %+v", got, v)
	}
}

func TestCreateTeamVMUsesTeamDefault(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	team := e.createTeam(tok, org, "core")
	userImg := e.createImage(tok, org, `{"name":"mine","scope":"user"}`)
	e.addVersion(userImg, 1, "latest")
	teamImg := e.createImage(tok, org, `{"name":"shared","scope":"team","teamId":"`+team.String()+`"}`)
	d := e.addVersion(teamImg, 2, "latest")
	defaults := "/api/orgs/" + org.String() + "/image-defaults/"
	if rec := e.send("PUT", defaults+"user", tok, `{"ref":"mine"}`); rec.Code != 204 {
		t.Fatal(rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", defaults+"team/"+team.String(), tok, `{"ref":"core/shared"}`); rec.Code != 204 {
		t.Fatal(rec.Code, rec.Body.String())
	}
	e.moveNode(node, e.teamAccount(team))
	got := e.createVM(tok, e.teamAccount(team), vmBody("a", node))
	v := e.vmImage(org, got.ID)
	if got.ImageSource != "team-default" || v.ImageRef != "core/shared@"+d || v.ImageDigest != d || *v.ImageID != teamImg {
		t.Fatalf("json %+v, stored %+v", got, v)
	}
}

func TestCreateVMAmbiguousImage(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	e.addVersion(e.createImage(tok, org, `{"name":"base","scope":"org"}`), 1, "latest")
	e.addVersion(e.createImage(tok, org, `{"name":"base","scope":"user"}`), 2, "latest")
	rec := e.send("POST", vmsPath(e.orgAccount(org)), tok, imageVMBody("a", node, "base"))
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "me/base") || !strings.Contains(rec.Body.String(), "org/base") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", vmsPath(e.orgAccount(org)), tok, imageVMBody("a", node, "org/base")); rec.Code != 201 {
		t.Fatalf("qualified: %d %s", rec.Code, rec.Body.String())
	}
}

func TestForkKeepsImage(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	img := e.createImage(tok, org, `{"name":"base","scope":"org"}`)
	d := e.addVersion(img, 1, "latest")
	src := e.createVM(tok, e.orgAccount(org), imageVMBody("a", node, "base"))
	sn := e.takeSnapshot(tok, e.orgAccount(org), src.ID, `{"name":"base"}`)
	e.snapshotsReady()
	rec := e.send("POST", snapshotsPath(e.orgAccount(org), src.ID)+"/"+sn.ID+"/fork", tok, `{"name":"b"}`)
	if rec.Code != 201 {
		t.Fatalf("fork: %d %s", rec.Code, rec.Body.String())
	}
	var fork vmJSONTest
	decode(t, rec, &fork)
	v := e.vmImage(org, fork.ID)
	if v.ImageRef != "base" || v.ImageDigest != d || v.ImageID == nil || *v.ImageID != img || fork.ImageSource != "explicit" {
		t.Fatalf("fork %+v stored %+v", fork, v)
	}
}
