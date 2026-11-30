package main

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	imgApp  = `{"id":"i-app","name":"app","description":"Web app","ref":"default/app","platform":false,"recipeRevision":3,"createdBy":"u2","tags":{"team":"web"},"versionTags":{"latest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","v1":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},"latestDigest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","sizeBytes":157286400,"lastBuildState":"succeeded","pushError":"","createdAt":"2026-11-19T10:00:00Z"}`
	imgTool = `{"id":"i-tool","name":"tool","description":"","ref":"default/tool","platform":false,"recipeRevision":null,"createdBy":"u1","tags":{},"versionTags":{},"latestDigest":"","sizeBytes":0,"lastBuildState":"","pushError":"manifest is not linux/amd64","createdAt":"2026-11-19T13:00:00Z"}`
	imgStd  = `{"id":"i-std","name":"standard","description":"","ref":"platform/standard","platform":true,"recipeRevision":null,"createdBy":"u0","tags":{},"versionTags":{},"latestDigest":"","sizeBytes":0,"lastBuildState":"","pushError":"","createdAt":"2026-11-01T00:00:00Z"}`
)

func imageHub(t *testing.T) (*fakeHub, *cli, func() string, func() string) {
	h := newFakeHub(t)
	meOneOrg(h)
	h.on("GET /api/accounts/a1/images", 200, `[`+imgStd+`,`+imgApp+`,`+imgTool+`]`)
	h.on("GET /api/orgs/o1/members", 200, `[{"id":"u1","name":"Ada Lovelace"},{"id":"u2","name":"Grace Hopper"}]`)
	c, out, errb := newTestCLI(t, h)
	return h, c, out.String, errb.String
}

func TestImageListGolden(t *testing.T) {
	_, c, out, errb := imageHub(t)
	mustRun(t, c, errb, 0, "image", "list")
	golden(t, "image-list.golden", out())
}

func TestImageShowGolden(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("GET /api/accounts/a1/images/i-tool", 200, imgTool)
	mustRun(t, c, errb, 0, "image", "show", "tool")
	golden(t, "image-show.golden", out())
}

func TestImageAmbiguousBareName(t *testing.T) {
	h, c, _, errb := imageHub(t)
	h.on("GET /api/accounts/a1/images", 200, `[`+imgApp+`,`+strings.NewReplacer("i-tool", "i-t2", `"tool"`, `"app"`, "default/tool", "other/app").Replace(imgTool)+`]`)
	mustRun(t, c, errb, 2, "image", "show", "app")
	if !strings.Contains(errb(), "default/app, other/app") {
		t.Errorf("stderr %s", errb())
	}
}

func TestImageBuildsGolden(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("GET /api/accounts/a1/images/i-app/builds", 200, `[{"id":"b2","imageId":"i-app","revision":3,"state":"failed","automatic":true,"queuedAt":"2026-11-19T14:00:00Z","digest":"","error":"step 4 failed"},{"id":"b1","imageId":"i-app","revision":2,"state":"succeeded","queuedAt":"2026-11-19T12:00:00Z","digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","error":""}]`)
	mustRun(t, c, errb, 0, "image", "builds", "default/app")
	golden(t, "image-builds.golden", out())
}

func TestImageVersionsGolden(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("GET /api/accounts/a1/images/i-app/versions", 200, `[{"digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","source":"build","revision":3,"buildId":"b1","sizeBytes":157286400,"createdAt":"2026-11-19T12:30:00Z","tags":["latest"]},{"digest":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","source":"push","revision":null,"buildId":null,"sizeBytes":1024,"createdAt":"2026-11-18T09:00:00Z","tags":["v1"]}]`)
	mustRun(t, c, errb, 0, "image", "versions", "app")
	golden(t, "image-versions.golden", out())
}

func TestImageBuildFollowStreamsLog(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("POST /api/accounts/a1/images/i-app/builds", 202, `{"buildId":"b9"}`)
	h.onFunc("GET /api/accounts/a1/images/i-app/builds/b9/log", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("follow") != "1" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		io.WriteString(w, "data: step 1\n\ndata: \x1b[31mred\n\nevent: end\ndata: failed\n\n")
	})
	h.on("GET /api/accounts/a1/images/i-app/builds/b9", 200, `{"id":"b9","state":"failed","error":"boom"}`)
	mustRun(t, c, errb, 1, "image", "build", "app", "--follow")
	if out() != "step 1\n?[31mred\n" || !strings.Contains(errb(), "build failed: boom") {
		t.Errorf("stdout %q stderr %q", out(), errb())
	}
}

func TestImageDefaultSet(t *testing.T) {
	h, c, _, errb := imageHub(t)
	h.on("PUT /api/accounts/a1/image-default", 204, "")
	h.on("GET /api/accounts/a1/image-default", 200, `{"configured":{"ref":"default/app:v1","unusable":false},"effective":{"ref":"default/app:v1","source":"account","digest":"sha256:b"}}`)
	h.on("DELETE /api/accounts/a1/image-default", 204, "")
	mustRun(t, c, errb, 0, "image", "default", "set", "default/app:v1")
	if got := h.calls("PUT /api/accounts/a1/image-default")[0].Body; got != `{"ref":"default/app:v1"}` {
		t.Errorf("body %s", got)
	}
	mustRun(t, c, errb, 0, "image", "default", "show")
	mustRun(t, c, errb, 0, "image", "default", "clear")
	if len(h.calls("DELETE /api/accounts/a1/image-default")) != 1 {
		t.Error("no DELETE")
	}
}

func TestImageDefaultShowUnusable(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("GET /api/accounts/a1/image-default", 200, `{"configured":{"ref":"default/app:v1","unusable":true},"effective":null}`)
	mustRun(t, c, errb, 0, "image", "default", "show")
	if !strings.Contains(out(), "default/app:v1 (not usable, VM create needs --image)") || strings.Contains(out(), "platform") {
		t.Errorf("stdout %q", out())
	}
}

func TestRecipePushTarsDir(t *testing.T) {
	h, c, _, errb := imageHub(t)
	var refsHeader, ctype string
	var names []string
	h.onFunc("PUT /api/accounts/a1/images/i-app/recipe", func(w http.ResponseWriter, r *http.Request) {
		refsHeader, ctype = r.Header.Get("X-Observatory-Refs"), r.Header.Get("Content-Type")
		io.WriteString(w, `{"revision":4}`)
	})
	dir := t.TempDir()
	for name, body := range map[string]string{
		"Dockerfile":          "FROM scratch\n",
		"app/main.go":         "package main\n",
		"node_modules/x/y.js": "x",
		"debug.log":           "x",
		"keep.log":            "x",
		"sub/trace.log":       "x",
		".dockerignore":       "# deps\nnode_modules\n*.log\n!keep.log\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustRun(t, c, errb, 0, "image", "recipe", "push", "default/app", dir, "--ref", "secret:NPM_TOKEN", "--ref", "integration:github")
	zr, err := gzip.NewReader(strings.NewReader(h.calls("PUT /api/accounts/a1/images/i-app/recipe")[0].Body))
	if err != nil {
		t.Fatal(err)
	}
	for tr := tar.NewReader(zr); ; {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, hdr.Name)
	}
	slices.Sort(names)
	if want := []string{".dockerignore", "Dockerfile", "app/main.go", "keep.log", "sub/trace.log"}; !slices.Equal(names, want) {
		t.Errorf("tar holds %v, want %v", names, want)
	}
	if ctype != "application/gzip" {
		t.Errorf("content type %s", ctype)
	}
	if want := `[{"kind":"secret","name":"NPM_TOKEN"},{"kind":"integration","name":"github"}]`; refsHeader != want {
		t.Errorf("refs %s", refsHeader)
	}
}

func TestRecipePull(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("GET /api/accounts/a1/images/i-app/recipe", 200, `{"revision":3,"files":[{"path":"Dockerfile","mode":420,"size":5,"content":"FROM x"},{"path":"bin/blob","mode":493,"size":3,"content":null}],"refs":[{"kind":"secret","name":"NPM_TOKEN"}]}`)
	h.on("GET /api/accounts/a1/images/i-app/recipe/files/bin/blob", 200, "\x00\x01\x02")
	dir := filepath.Join(t.TempDir(), "out")
	mustRun(t, c, errb, 0, "image", "recipe", "pull", "app", dir)
	if b, _ := os.ReadFile(filepath.Join(dir, "bin", "blob")); string(b) != "\x00\x01\x02" {
		t.Errorf("blob %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "Dockerfile")); string(b) != "FROM x" {
		t.Errorf("Dockerfile %q", b)
	}
	if !strings.Contains(out(), "--ref secret:NPM_TOKEN") {
		t.Errorf("stdout %s", out())
	}
}

func TestImagePushShellsOutToDocker(t *testing.T) {
	h, c, _, errb := imageHub(t)
	_ = h
	bin, logFile := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	script := "#!/bin/sh\necho \"$@\" >> " + logFile + "\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	c.lookPath = exec.LookPath
	c.runProg = func(path string, argv []string) error {
		cmd := exec.Command(path, argv[1:]...)
		return cmd.Run()
	}
	mustRun(t, c, errb, 0, "image", "push", "default/app:v2", "local:dev")
	host := strings.TrimPrefix(c.hub(), "http://")
	want := "tag local:dev " + host + "/i/i-app:v2\npush " + host + "/i/i-app:v2\n"
	if got, _ := os.ReadFile(logFile); string(got) != want {
		t.Errorf("docker calls %q, want %q", got, want)
	}
	mustRun(t, c, errb, 2, "image", "push", "platform/standard", "local:dev")
}

func TestImageUpdateSendsOnlyGivenFields(t *testing.T) {
	h, c, _, errb := imageHub(t)
	h.on("PATCH /api/accounts/a1/images/i-app", 200, imgApp)
	mustRun(t, c, errb, 0, "image", "update", "app", "--description", "")
	mustRun(t, c, errb, 0, "image", "update", "app", "--name", "web")
	calls := h.calls("PATCH /api/accounts/a1/images/i-app")
	if calls[0].Body != `{"description":""}` || calls[1].Body != `{"name":"web"}` {
		t.Errorf("bodies %s %s", calls[0].Body, calls[1].Body)
	}
	mustRun(t, c, errb, 2, "image", "update", "app")
}

func TestImageAuto(t *testing.T) {
	h, c, out, errb := imageHub(t)
	auto := strings.Replace(imgApp, `"pushError":""`, `"pushError":"","autoSchedule":"weekly","autoOnBaseChange":true,"autoError":"secret NPM_TOKEN no longer exists","autoNeedsApproval":true`, 1)
	h.on("PATCH /api/accounts/a1/images/i-app", 200, auto)
	h.on("GET /api/accounts/a1/images/i-app", 200, auto)
	mustRun(t, c, errb, 0, "image", "auto", "app", "--schedule", "weekly", "--on-base-change")
	mustRun(t, c, errb, 0, "image", "auto", "app", "--schedule", "off")
	mustRun(t, c, errb, 0, "image", "auto", "app", "--on-base-change=false")
	mustRun(t, c, errb, 0, "image", "auto", "app", "--approve")
	calls := h.calls("PATCH /api/accounts/a1/images/i-app")
	if len(calls) != 4 || calls[0].Body != `{"autoSchedule":"weekly","autoOnBaseChange":true,"approveRevision":3}` || calls[1].Body != `{"autoSchedule":""}` ||
		calls[2].Body != `{"autoOnBaseChange":false}` || calls[3].Body != `{"approveRevision":3}` {
		t.Errorf("bodies %+v", calls)
	}
	if !strings.Contains(out(), "Automatic rebuilds of default/app: weekly, on base change, revision r3 needs approval (image auto --approve).") {
		t.Errorf("stdout %s", out())
	}
	mustRun(t, c, errb, 2, "image", "auto", "app", "--schedule", "hourly")
	mustRun(t, c, errb, 2, "image", "auto", "tool", "--approve")
	if !strings.Contains(errb(), "image default/tool has no recipe") {
		t.Errorf("stderr %s", errb())
	}
	before := len(out())
	mustRun(t, c, errb, 0, "image", "show", "app")
	golden(t, "image-show-auto.golden", out()[before:])
}

func TestImageCancel(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("GET /api/accounts/a1/images/i-app/builds", 200, `[{"id":"b9","imageId":"i-app","revision":3,"state":"running"}]`)
	h.on("GET /api/accounts/a1/images/i-tool/builds", 200, `[]`)
	h.on("POST /api/accounts/a1/images/i-app/builds/b9/cancel", 200, `{"id":"b9","state":"cancelled"}`)
	mustRun(t, c, errb, 0, "image", "cancel", "b9")
	if len(h.calls("POST /api/accounts/a1/images/i-app/builds/b9/cancel")) != 1 || !strings.Contains(out(), "Build b9 cancelled.") {
		t.Errorf("stdout %s", out())
	}
}

func TestImageTagAndVersionDelete(t *testing.T) {
	h, c, _, errb := imageHub(t)
	digest := "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	h.on("DELETE /api/accounts/a1/images/i-app/tags/v1", 204, "")
	h.on("DELETE /api/accounts/a1/images/i-app/versions/"+digest, 204, "")
	mustRun(t, c, errb, 0, "image", "tag", "delete", "app", "v1")
	mustRun(t, c, errb, 2, "image", "versions", "delete", "app", digest)
	if n := len(h.calls("DELETE /api/accounts/a1/images/i-app/versions/" + digest)); n != 0 {
		t.Fatalf("deleted without confirmation: %d", n)
	}
	mustRun(t, c, errb, 0, "image", "versions", "delete", "app", digest, "-y")
	if len(h.calls("DELETE /api/accounts/a1/images/i-app/tags/v1")) != 1 || len(h.calls("DELETE /api/accounts/a1/images/i-app/versions/"+digest)) != 1 {
		t.Error("delete calls missing")
	}
}

func withSource(img string) string {
	return strings.Replace(img, `"pushError":""`, `"pushError":"","source":{"repo":"o/r","ref":"main","path":"img"}`, 1)
}

func TestImageSourceSet(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("PUT /api/accounts/a1/images/i-app/source", 200, withSource(imgApp))
	mustRun(t, c, errb, 0, "image", "source", "app", "github", "o/r@main:img")
	mustRun(t, c, errb, 0, "image", "source", "app", "github", "o/r")
	calls := h.calls("PUT /api/accounts/a1/images/i-app/source")
	if calls[0].Body != `{"github":{"repo":"o/r","ref":"main","path":"img"}}` || calls[1].Body != `{"github":{"repo":"o/r"}}` {
		t.Errorf("bodies %+v", calls)
	}
	if !strings.Contains(out(), "Source of default/app: github o/r@main:img") {
		t.Errorf("stdout %s", out())
	}
}

func TestImageSourceNone(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("DELETE /api/accounts/a1/images/i-app/source", 200, imgApp)
	mustRun(t, c, errb, 0, "image", "source", "app", "--none")
	if len(h.calls("DELETE /api/accounts/a1/images/i-app/source")) != 1 || !strings.Contains(out(), "Source of default/app: none") {
		t.Errorf("stdout %s", out())
	}
}

func TestImageSourceShow(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("GET /api/accounts/a1/images/i-app", 200, withSource(imgApp))
	mustRun(t, c, errb, 0, "image", "source", "app")
	if !strings.Contains(out(), "Source of default/app: github o/r@main:img") {
		t.Errorf("stdout %s", out())
	}
}

func TestImageSourceBadArg(t *testing.T) {
	_, c, _, errb := imageHub(t)
	for _, a := range [][]string{{"github", "o"}, {"github", "o/r@"}, {"github", "o/r:"}, {"github", "o/r:../x"}, {"github", "o/r@a..b"}, {"gitlab", "o/r"}, {"github"}, {"--none", "github", "o/r"}} {
		mustRun(t, c, errb, 2, append([]string{"image", "source", "app"}, a...)...)
	}
	if !strings.Contains(errb(), "owner/repo[@ref][:path]") {
		t.Errorf("stderr %s", errb())
	}
}

func TestImageShowSource(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("GET /api/accounts/a1/images/i-app", 200, withSource(imgApp))
	mustRun(t, c, errb, 0, "image", "show", "app")
	if !strings.Contains(out(), "Source") || !strings.Contains(out(), "github o/r@main:img") {
		t.Errorf("stdout %s", out())
	}
}

func TestImageBuildsShowsCommit(t *testing.T) {
	h, c, out, errb := imageHub(t)
	h.on("GET /api/accounts/a1/images/i-app/builds", 200, `[{"id":"b1","imageId":"i-app","revision":2,"state":"succeeded","queuedAt":"2026-11-19T12:00:00Z","digest":"","error":"","source":"github:o/r@0123456789abcdef0123456789abcdef01234567:img"}]`)
	mustRun(t, c, errb, 0, "image", "builds", "default/app")
	if !strings.Contains(out(), "r2 @0123456") || strings.Contains(out(), "0123456789") {
		t.Errorf("stdout %s", out())
	}
}
