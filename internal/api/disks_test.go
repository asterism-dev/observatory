package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/proto"
	"github.com/asterism-dev/observatory/internal/store"
)

func disksPath(acc uuid.UUID) string { return "/api/accounts/" + acc.String() + "/disks" }

type diskTest struct {
	ID, Name, State, Warning string
	SizeGB                   int
	AccountID, CreatedBy     string
	Tags                     map[string]string
	Attachment               *struct{ MountPath string }
	CanUpdate, CanDelete     bool
	CanUse                   bool
}

func (e *env) createDisk(tok string, acc uuid.UUID, body string) diskTest {
	e.t.Helper()
	rec := e.send("POST", disksPath(acc), tok, body)
	if rec.Code != 201 {
		e.t.Fatalf("create disk %s: %d %s", body, rec.Code, rec.Body.String())
	}
	var got diskTest
	decode(e.t, rec, &got)
	return got
}

func (e *env) listDisks(tok string, acc uuid.UUID) []diskTest {
	e.t.Helper()
	rec := e.do("GET", disksPath(acc), tok)
	if rec.Code != 200 {
		e.t.Fatalf("list disks: %d %s", rec.Code, rec.Body.String())
	}
	var got struct{ Disks []diskTest }
	decode(e.t, rec, &got)
	return got.Disks
}

func diskBody(name string, size int) string {
	b, _ := json.Marshal(size)
	return `{"name":"` + name + `","sizeGB":` + string(b) + `}`
}

func (e *env) markReady() {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), "UPDATE disks SET ready_gb = size_gb"); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) attach(org uuid.UUID, vm, disk string) {
	e.t.Helper()
	_, _, err := e.store.SetVMDisks(context.Background(), org, uuid.MustParse(vm), []store.VMDisk{{DiskID: uuid.MustParse(disk), MountPath: "/data"}}, true)
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestCreateDisk(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(acc, bob, "member")

	d := e.createDisk(bobTok, acc, diskBody("data", 10))
	if d.State != "creating" || d.SizeGB != 10 || d.AccountID != acc.String() || d.CreatedBy != bob.ID.String() || !d.CanUse || !d.CanDelete {
		t.Fatalf("%+v", d)
	}
	for _, body := range []string{diskBody("Data", 1), diskBody("d", 0), diskBody("d", 4097)} {
		if rec := e.send("POST", disksPath(acc), bobTok, body); rec.Code != 400 {
			t.Fatalf("%s: %d", body, rec.Code)
		}
	}
	if rec := e.send("POST", disksPath(acc), bobTok, diskBody("data", 1)); rec.Code != 409 {
		t.Fatalf("duplicate: %d", rec.Code)
	}
	if es := e.audit("disk:create"); len(es) != 1 || es[0].Details["name"] != "data" || es[0].Details["sizeGB"] != float64(10) {
		t.Fatalf("audit: %+v", es)
	}
}

func TestViewerCannotCopyDisk(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	viewer, viewerTok := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	e.addMember(org, bob, store.RoleMember)
	e.addMember(org, viewer, store.RoleMember)
	e.bindAccount(acc, bob, "member")
	e.bindAccount(acc, viewer, "viewer")
	node := e.enrolledNode(ownerTok, org, "n1")
	d := e.createDisk(bobTok, acc, diskBody("data", 1))

	copyPath := disksPath(acc) + "/" + d.ID + "/copy"
	if rec := e.send("POST", copyPath, viewerTok, `{"name":"c"}`); rec.Code != 403 {
		t.Fatalf("viewer copy: %d", rec.Code)
	}
	if e.deniedRows("compute:disk:use") != 1 {
		t.Fatal("no denied row for viewer copy")
	}
	e.markReady()
	if rec := e.send("POST", copyPath, bobTok, `{"name":"c1"}`); rec.Code != 201 || strings.Contains(rec.Body.String(), `"warning"`) {
		t.Fatalf("idle copy: %d %s", rec.Code, rec.Body.String())
	}
	v := e.createVM(bobTok, acc, vmBody("dev", node))
	e.attach(org, v.ID, d.ID)
	rec := e.send("POST", copyPath, bobTok, `{"name":"c2"}`)
	var got diskTest
	decode(t, rec, &got)
	if rec.Code != 201 || got.Warning == "" || got.Name != "c2" || got.AccountID != acc.String() {
		t.Fatalf("attached copy: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit("disk:copy"); len(es) != 2 || es[0].Details["source"] != d.ID {
		t.Fatalf("audit: %+v", es)
	}
}

func TestCopyMissingSource(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	acc := e.orgAccount(org)
	d := e.createDisk(tok, acc, diskBody("data", 1))
	e.markReady()
	if err := e.disks.SetStatus(context.Background(), statusWithFiles()); err != nil {
		t.Fatal(err)
	}
	if rec := e.send("POST", disksPath(acc)+"/"+d.ID+"/copy", tok, `{"name":"c"}`); rec.Code != 409 {
		t.Fatalf("missing source: %d %s", rec.Code, rec.Body.String())
	}
}

func TestGrowDiskAPI(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	acc := e.orgAccount(org)
	node := e.enrolledNode(tok, org, "n1")
	d := e.createDisk(tok, acc, diskBody("data", 2))
	v := e.createVM(tok, acc, vmBody("dev", node))
	e.attach(org, v.ID, d.ID)
	if rec := e.do("POST", vmsPath(acc)+"/"+v.ID+"/start", tok); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	e.markReady()
	path := disksPath(acc) + "/" + d.ID + "/grow"
	if rec := e.send("POST", path, tok, `{"sizeGB":4}`); rec.Code != 409 {
		t.Fatalf("no restart flag: %d %s", rec.Code, rec.Body.String())
	}
	for _, body := range []string{`{"sizeGB":2,"restartAllowed":true}`, `{"sizeGB":4097,"restartAllowed":true}`} {
		if rec := e.send("POST", path, tok, body); rec.Code != 400 {
			t.Fatalf("%s: %d", body, rec.Code)
		}
	}
	rec := e.send("POST", path, tok, `{"sizeGB":4,"restartAllowed":true}`)
	var got diskTest
	decode(t, rec, &got)
	if rec.Code != 200 || got.SizeGB != 4 || got.State != "growing" {
		t.Fatalf("grow: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit("disk:grow"); len(es) != 1 || es[0].Details["sizeGB"] != float64(4) {
		t.Fatalf("audit: %+v", es)
	}
}

func TestForceReleaseAPI(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	acc := e.orgAccount(org)
	node := e.enrolledNode(tok, org, "n1")
	d := e.createDisk(tok, acc, diskBody("data", 1))
	v := e.createVM(tok, acc, vmBody("dev", node))
	path := disksPath(acc) + "/" + d.ID + "/release"
	if rec := e.do("POST", path, tok); rec.Code != 409 {
		t.Fatalf("idle: %d", rec.Code)
	}
	e.attach(org, v.ID, d.ID)
	if rec := e.do("POST", path, tok); rec.Code != 409 {
		t.Fatalf("attached: %d", rec.Code)
	}
	if _, _, err := e.store.SetVMDisks(context.Background(), org, uuid.MustParse(v.ID), nil, true); err != nil {
		t.Fatal(err)
	}
	if rec := e.do("POST", path, tok); rec.Code != 204 {
		t.Fatalf("releasing: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit("disk:release"); len(es) != 1 {
		t.Fatalf("audit: %+v", es)
	}
	if rec := e.do("DELETE", disksPath(acc)+"/"+d.ID, tok); rec.Code != 204 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit("disk:delete"); len(es) != 1 {
		t.Fatalf("audit: %+v", es)
	}
}

func TestDiskListByRole(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	for _, u := range []store.User{bob, carol} {
		e.addMember(org, u, store.RoleMember)
	}
	e.bindAccount(acc, bob, "member")
	e.bindAccount(acc, carol, "viewer")
	e.createDisk(bobTok, acc, diskBody("one", 1))
	e.createDisk(bobTok, acc, diskBody("two", 1))

	for tok, member := range map[string]bool{bobTok: true, carolTok: false} {
		got := e.listDisks(tok, acc)
		if len(got) != 2 {
			t.Fatalf("sees %d", len(got))
		}
		for _, d := range got {
			if d.CanUse != member || d.CanUpdate != member || d.CanDelete != member {
				t.Fatalf("member %v perms: %+v", member, d)
			}
		}
	}
}

func TestDiskResponsesHaveNoKeys(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	acc := e.orgAccount(org)
	node := e.enrolledNode(tok, org, "n1")
	d := e.createDisk(tok, acc, diskBody("data", 1))
	v := e.createVM(tok, acc, vmBody("dev", node))
	e.attach(org, v.ID, d.ID)
	e.markReady()
	st, err := e.store.StorageState(context.Background())
	if err != nil || len(st.Exports) != 1 {
		t.Fatalf("%v %+v", err, st)
	}
	secrets := []string{st.Exports[0].PSK}
	bodies := []string{
		e.do("GET", disksPath(acc), tok).Body.String(),
		e.do("GET", disksPath(acc)+"/"+d.ID, tok).Body.String(),
		e.send("POST", disksPath(acc)+"/"+d.ID+"/copy", tok, `{"name":"c"}`).Body.String(),
		e.send("POST", disksPath(acc)+"/"+d.ID+"/grow", tok, `{"sizeGB":3,"restartAllowed":true}`).Body.String(),
		e.do("GET", vmsPath(acc), tok).Body.String(),
		e.do("GET", vmsPath(acc)+"/"+v.ID, tok).Body.String(),
	}
	es, err := e.store.AuditEntries(context.Background(), store.AuditFilter{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	for _, en := range es {
		b, _ := json.Marshal(en.Details)
		bodies = append(bodies, string(b))
	}
	for _, body := range bodies {
		for _, s := range secrets {
			if strings.Contains(body, s) || strings.Contains(body, "psk") || strings.Contains(body, "nbd://") {
				t.Fatalf("leak in %s", body)
			}
		}
	}
}

func statusWithFiles() proto.StorageStatus {
	return proto.StorageStatus{Files: []proto.StorageFile{}, Version: "v"}
}

func (e *env) deniedRows(action string) int {
	n := 0
	for _, en := range e.audit(action) {
		if en.Result == store.ResultDenied {
			n++
		}
	}
	return n
}

func TestDiskAuthorizationDenied(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	viewer, viewerTok := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	e.addMember(org, bob, store.RoleMember)
	e.addMember(org, viewer, store.RoleMember)
	e.bindAccount(acc, bob, "member")
	e.bindAccount(acc, viewer, "viewer")
	d := e.createDisk(bobTok, acc, diskBody("data", 1))
	base := disksPath(acc) + "/" + d.ID

	for _, c := range []struct{ method, path, body, action string }{
		{"POST", base + "/copy", `{"name":"c"}`, "compute:disk:use"},
		{"POST", base + "/grow", `{"sizeGB":2}`, "compute:disk:update"},
		{"POST", base + "/release", "", "compute:disk:update"},
		{"DELETE", base, "", "compute:disk:delete"},
	} {
		before := e.deniedRows(c.action)
		if rec := e.send(c.method, c.path, viewerTok, c.body); rec.Code != 403 {
			t.Fatalf("viewer %s %s: %d", c.method, c.path, rec.Code)
		}
		if e.deniedRows(c.action) != before+1 {
			t.Fatalf("no denied row for %s", c.path)
		}
	}
}

func TestDiskForeignOrgNotFound(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	_, otherTok := e.user("bob")
	e.createOrg(tok, "Acme")
	other := e.createOrg(otherTok, "Other")
	otherAcc := e.orgAccount(other)
	d := e.createDisk(otherTok, otherAcc, diskBody("data", 1))
	base := disksPath(otherAcc) + "/" + d.ID

	for _, c := range []struct{ method, path, body string }{
		{"GET", base, ""},
		{"POST", base + "/copy", `{"name":"c"}`},
		{"POST", base + "/grow", `{"sizeGB":2}`},
		{"POST", base + "/release", ""},
		{"DELETE", base, ""},
	} {
		if rec := e.send(c.method, c.path, tok, c.body); rec.Code != 404 {
			t.Fatalf("%s %s: %d", c.method, c.path, rec.Code)
		}
	}
}

func TestCopyWarnsWhileSourceSettles(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	acc := e.orgAccount(org)
	d := e.createDisk(tok, acc, diskBody("data", 1))
	path := disksPath(acc) + "/" + d.ID + "/copy"
	var got diskTest
	rec := e.send("POST", path, tok, `{"name":"c1"}`)
	decode(t, rec, &got)
	if rec.Code != 201 || got.Warning == "" {
		t.Fatalf("creating source: %d %s", rec.Code, rec.Body.String())
	}
	e.markReady()
	rec = e.send("POST", path, tok, `{"name":"c2"}`)
	if rec.Code != 201 || strings.Contains(rec.Body.String(), `"warning"`) {
		t.Fatalf("ready source: %d %s", rec.Code, rec.Body.String())
	}
}
