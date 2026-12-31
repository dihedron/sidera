package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/jackc/pgx/v5"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/serve/store"
)

func chrome(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "headless_shell"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	t.Skip("no Chrome or Chromium on this machine")
	return ""
}

// again repeats an action whose element the page replaced, as it does with the
// state of a run that goes on, between finding it and using it. Nothing was
// clicked or typed then.
func again(do chromedp.Action[chromedp.Void]) chromedp.Action[chromedp.Void] {
	return func(ctx context.Context, target *chromedp.Target) (chromedp.Void, error) {
		for {
			v, err := do(ctx, target)
			gone := err != nil && (strings.Contains(err.Error(), "Could not find node with given id") || strings.Contains(err.Error(), "No node with given id found"))
			if !gone || ctx.Err() != nil {
				return v, err
			}
		}
	}
}

// The pages in a real browser, whose Content-Security-Policy counts: sign in
// with the keyboard, simulate, follow, apply, cancel, resume; what a host
// prints stays text.
func TestBrowser(t *testing.T) {
	browser := chrome(t)
	w := newSite(t)
	w.signIn("admin", w.first).furnish()
	alloc, stop := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(browser), chromedp.NoSandbox, chromedp.Env("TZ=Asia/Kolkata"),
		chromedp.StartTimeout(time.Minute))...)
	defer stop()
	ctx, stop := chromedp.NewContext(alloc)
	defer stop()
	ctx, stop = context.WithTimeout(ctx, 2*time.Minute) // a busy machine takes long to start it
	defer stop()
	var complaints []string
	if err := chromedp.Listen(ctx, func(e any) {
		switch e := e.(type) {
		case *page.EventJavascriptDialogOpening:
			go func() {
				_, _ = chromedp.Call(ctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: true})
			}()
		case *runtime.EventExceptionThrown:
			complaints = append(complaints, fmt.Sprint(e.ExceptionDetails))
		case *runtime.EventConsoleAPICalled:
			if e.Type == "error" {
				for _, a := range e.Args {
					complaints = append(complaints, string(a.Value))
				}
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	step := func(name string, actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		parent := ctx
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		for i := range actions {
			actions[i] = again(actions[i])
		}
		if err := chromedp.Do(ctx, actions...); err != nil {
			html, _ := chromedp.Run(parent, chromedp.OuterHTML(chromedp.CSS("html")))
			t.Fatalf("%s: %v\n%s\n%v", name, err, html, complaints)
		}
	}
	shot := func(name string) {
		if dir := os.Getenv("SERVE_TEST_SHOTS"); dir != "" {
			b, err := chromedp.Run(ctx, chromedp.FullScreenshot(90))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir+"/"+name+".png", b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	has := func(text string) chromedp.Action[chromedp.Void] {
		return func(ctx context.Context, target *chromedp.Target) (chromedp.Void, error) {
			for { // the page may be one that goes away
				there, err := chromedp.Evaluate[bool](`document.querySelector("main")?.innerText.includes(`+"`"+text+"`"+`) ?? false`)(ctx, target)
				if there || ctx.Err() != nil {
					return chromedp.Void{}, errors.Join(err, ctx.Err())
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
	}
	step("sign in", chromedp.EmulateViewport(1280, 900), chromedp.Navigate(w.url), chromedp.WaitVisible(chromedp.CSS(`input[name=name]`)))
	shot("login")
	// no mouse: the first field has the focus
	step("by keyboard", chromedp.KeyEvent("admin"+kb.Tab+password+kb.Enter), chromedp.WaitVisible(chromedp.CSS(`.app-nav`)), has("deploy"))
	step("a voyage", chromedp.Click(chromedp.CSS(`td a[href^="/voyages/"]`)), chromedp.WaitVisible(chromedp.CSS(`button[value=simulate]`)))
	shot("voyage")
	step("simulate", chromedp.Click(chromedp.CSS(`form.card summary`)), chromedp.SetValue(chromedp.CSS(`select[name="p.size"]`), "large"), chromedp.Click(chromedp.CSS(`button[value=simulate]`)), chromedp.WaitVisible(chromedp.CSS(`#state`)), has("<img src=x onerror=alert(1)>"), has("Would change"))
	if n, err := chromedp.Run(ctx, chromedp.Evaluate[int](`document.querySelectorAll("main img, #events button").length`)); n != 0 || err != nil {
		t.Errorf("the output of the course became a part of the page: %d, %v", n, err)
	}
	shot("simulated")
	w.hold.Store(true)
	step("apply it", chromedp.Click(chromedp.CSS(`button[hx-post$="/apply"]`)), chromedp.WaitVisible(chromedp.CSS(`button[hx-post$="/cancel"]`)))
	select {
	case <-w.asked:
	case <-time.After(20 * time.Second):
		t.Fatal("the run does not start")
	}
	shot("running")
	// the page follows the run without being loaded again
	if _, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`window.same = true`)); err != nil {
		t.Fatal(err)
	}
	// once it has started, as the button moves down with that
	step("cancel", has("Started"), chromedp.Click(chromedp.CSS(`button[hx-post$="/cancel"]`)), chromedp.WaitVisible(chromedp.CSS(`button[hx-post$="/resume"]`)))
	shot("interrupted")
	close(w.answer)
	if same, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`window.same === true`)); !same || err != nil {
		t.Errorf("the page was loaded again: %v", err)
	}
	step("resume", chromedp.Click(chromedp.CSS(`button[hx-post$="/resume"]`)), has("served /large"), has("succeeded"))
	shot("resumed")
	step("run it again", chromedp.Click(chromedp.CSS(`a[href*="?again="]`)), chromedp.WaitVisible(chromedp.CSS(`button[value=simulate]`)), has("Values of"))
	shot("again")
	step("change it", chromedp.Click(chromedp.CSS(`a[href$="/edit"]`)), chromedp.WaitVisible(chromedp.CSS(`textarea[name=params]`)), chromedp.SendKeys(chromedp.CSS(`input[name=limit]`), "host:web1"+kb.Enter), has("host:web1"))
	step("search", chromedp.Navigate(w.url+"/runs"), chromedp.SendKeys(chromedp.CSS(`input[name=text]`), "nobody"+kb.Enter), has("No runs."), chromedp.SetValue(chromedp.CSS(`input[name=text]`), "large"), chromedp.Click(chromedp.CSS(`.filters button`)), chromedp.WaitVisible(chromedp.CSS(`td a[href^="/runs/"]`)))
	shot("search")
	// there is no host here to print something
	db, err := pgx.Connect(t.Context(), dbostest.Shared(t).URL())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	if _, err := db.Exec(t.Context(), `INSERT INTO sidera_serve.events (account, run, part, seq, event) SELECT account, run, part, max(seq) + 1, $2 FROM sidera_serve.events WHERE account = $1 GROUP BY account, run, part`, w.account, testFile("output.json")); err != nil {
		t.Fatal(err)
	}
	step("back to the run", chromedp.Click(chromedp.CSS(`td a[href^="/runs/"]`)), chromedp.WaitVisible(chromedp.CSS(`#state`)), has("Result"), has("end served /large"))
	step("the output", chromedp.Click(chromedp.CSS(`.events details:has(.tabs) summary`)), has("listening on 443"))
	shot("stdout")
	step("the other tab, by keyboard", chromedp.Focus(chromedp.CSS(`.tabs input:checked`)), chromedp.KeyEvent(kb.ArrowRight), has("a \u241b[31mwarning"))
	shot("stderr")
	if n, err := chromedp.Run(ctx, chromedp.Evaluate[int](`document.querySelectorAll("main img").length + document.querySelector("main").innerText.includes("listening on 443")`)); n != 0 || err != nil {
		t.Errorf("both tabs are shown, or an output became a part of the page: %d, %v", n, err)
	}
	// what ran is asked for when the line is opened, and shown at once if the
	// operation printed nothing
	_, at := w.eventsAfter(t, testFile("commands.jsonl"))
	line := fmt.Sprintf(`.events details:has([data-load$="commands/%d.%d"])`, at.Part, at.Seq+8)
	step("what ran", chromedp.Reload(), chromedp.WaitVisible(chromedp.CSS(line)), chromedp.Click(chromedp.CSS(line+` > summary`)), has("write /etc/x"), has("it went away"))
	shot("command")
	step("its script", chromedp.Click(chromedp.CSS(line+` .did summary`)), has(`exec "$@"`))
	_, at = w.eventsAfter(t, testFile("requests.jsonl"))
	line = fmt.Sprintf(`.events details:has([data-load$="requests/%d.%d"])`, at.Part, at.Seq+10)
	step("what it asked for", chromedp.Reload(), chromedp.WaitVisible(chromedp.CSS(line)), chromedp.Click(chromedp.CSS(line+` > summary`)), has("grpcurl"))
	shot("request")
	step("the answer", chromedp.Click(chromedp.CSS(line+` label[for^="response"]`)), has("PermissionDenied: not you"))
	shot("response")
	if n, err := chromedp.Run(ctx, chromedp.Evaluate[int](`document.querySelectorAll("main img").length`)); n != 0 || err != nil {
		t.Errorf("a command became a part of the page: %d, %v", n, err)
	}
	// those of the page, and those of the events that came later
	times, err := chromedp.Run(ctx, chromedp.Evaluate[[][3]string](`[...document.querySelectorAll("main time")].map(t => [t.dateTime, t.textContent, t.title])`))
	if err != nil || len(times) < 5 {
		t.Errorf("times: %q, %v", times, err)
	}
	for _, x := range times {
		at, err := time.Parse(time.RFC3339, x[0])
		if local := at.Add(330 * time.Minute).Format("2006-01-02 15:04:05"); err != nil || x[1] != local && x[1] != local[11:] || x[2] != at.Format("2006-01-02 15:04:05 UTC") {
			t.Errorf("a time in India: %q, want %s", x, local)
		}
	}
	// a course that asks a person
	question, err := w.s.Ask(t.Context(), w.account, w.actor("admin"), w.asks(false), store.Apply, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.wait(question, store.Waiting)
	step("it waits for me", chromedp.Navigate(w.url), has("One run is waiting for your approval"), chromedp.Click(chromedp.CSS(`#waiting a`)), chromedp.Click(chromedp.CSS(`td a[href^="/runs/"]`)), chromedp.WaitVisible(chromedp.CSS(`#question button[value=yes]`)), has("<img src=x onerror=alert(1)>\u241b[31m go on?"))
	if n, err := chromedp.Run(ctx, chromedp.Evaluate[int](`document.querySelectorAll("main img, #question pre *").length`)); n != 0 || err != nil {
		t.Errorf("the question became a part of the page: %d, %v", n, err)
	}
	shot("question")
	step("yes", chromedp.SendKeys(chromedp.CSS(`#question textarea`), "looks <b>good</b>"), chromedp.Click(chromedp.CSS(`#question button[value=yes]`)), has("succeeded"), has("yes, by admin: looks <b>good</b>"))
	shot("answered")
	step("an error in the page", chromedp.Navigate(w.url+"/projects"), chromedp.SendKeys(chromedp.CSS(`input[name=name]`), "x"), chromedp.SendKeys(chromedp.CSS(`input[name=directory]`), "relative"+kb.Enter), chromedp.WaitVisible(chromedp.CSS(`#errors .alert`)))
	shot("projects")
	first := w.commit("first")
	step("a project from Git", chromedp.Navigate(w.url+"/projects"), chromedp.SendKeys(chromedp.CSS(`input[name=name]`), "gitted"), chromedp.SendKeys(chromedp.CSS(`input[name=url]`), address+kb.Enter),
		has("none: no commit is approved yet"), chromedp.WaitVisible(chromedp.CSS(`form[action$="/approve"] button`)), has("+def main(ctx):"))
	shot("proposal")
	step("approve", chromedp.Click(chromedp.CSS(`form[action$="/approve"] button`)), chromedp.WaitVisible(chromedp.CSS(`main article .badge-success`)), has(first))
	shot("approved")
	step("people", chromedp.Navigate(w.url+"/people"), has("everything"))
	shot("people")
	step("a program", chromedp.SendKeys(chromedp.CSS(`form[action="/programs"] input[name=name]`), "ci-shop"+kb.Enter), chromedp.WaitVisible(chromedp.CSS(`#tokens input[name=networks]`)))
	step("its token", chromedp.SendKeys(chromedp.CSS(`#tokens input[name=name]`), "build"+kb.Enter), has("not shown again"), has("sidera_"), chromedp.WaitVisible(chromedp.CSS(`#tokens form[action$="/remove"] button`)))
	shot("program")
	// the page of the API, with that token, under the policy of the pages
	made, err := chromedp.Run(ctx, chromedp.Evaluate[[]string](`[document.querySelector("main").innerText.match(/sidera_[A-Za-z0-9]+/)[0], location.href]`))
	if err != nil {
		t.Fatal(err)
	}
	step("the API", chromedp.Navigate(w.url+"/api-ui/#getMe"), chromedp.SendKeys(chromedp.CSS(`[data-variable=TOKEN]`), made[0]), chromedp.Click(chromedp.CSS(`#getMe button[type=submit]`)), has("200 OK, "), has(`"name": "ci-shop"`))
	shot("api")
	step("back to the program", chromedp.Navigate(made[1]), chromedp.WaitVisible(chromedp.CSS(`#tokens form[action$="/remove"] button`)))
	step("take it away", chromedp.Click(chromedp.CSS(`#tokens form[action$="/remove"] button`)), has("No tokens."))
	// a schedule with the rights of the program
	id, err := strconv.ParseInt(path.Base(made[1]), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.Grant(t.Context(), w.account, store.Server(), store.Subject{User: id}, store.Operator, store.Account); err != nil {
		t.Fatal(err)
	}
	step("the voyage again", chromedp.Navigate(w.url), chromedp.Click(chromedp.CSS(`td a[href^="/voyages/"]`)), chromedp.Click(chromedp.CSS(`a[href$="/schedules/new"]`)), chromedp.WaitVisible(chromedp.CSS(`input[name=spec]`)), has("The next times appear here"))
	step("the next times", chromedp.SendKeys(chromedp.CSS(`input[name=spec]`), "30 2 * * *"), has("02:30 IST"), has("02:30:00"))
	step("a mistake", chromedp.SendKeys(chromedp.CSS(`input[name=spec]`), " *"), has("want the five fields"))
	step("no mistake", chromedp.KeyEvent(kb.Backspace+kb.Backspace), has("02:30 IST"))
	shot("schedule")
	step("add it", chromedp.SetValue(chromedp.CSS(`select[name=program]`), strconv.FormatInt(id, 10)), chromedp.SendKeys(chromedp.CSS(`input[name=name]`), "nightly"+kb.Enter), chromedp.WaitVisible(chromedp.CSS(`button[hx-post$="/off"]`)), has("never"))
	if _, err := db.Exec(t.Context(), `UPDATE sidera_serve.schedules SET next_at = now() WHERE account = $1`, w.account); err != nil {
		t.Fatal(err)
	}
	if err := func() error {
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if runs, err := w.s.Runs(t.Context(), w.account, store.Server(), store.RunFilter{Text: "nightly", Limit: 1}); len(runs) > 0 || err != nil {
				return err
			}
		}
		return errors.New("the schedule starts no run")
	}(); err != nil {
		t.Fatal(err)
	}
	step("turn it off", chromedp.Click(chromedp.CSS(`button[hx-post$="/off"]`)), chromedp.WaitVisible(chromedp.CSS(`button[hx-post$="/on"]`)), has("ci-shop schedule nightly"))
	shot("schedules")
	step("its run", chromedp.Click(chromedp.CSS(`td[data-label=Last] a[href^="/runs/"]`)), chromedp.WaitVisible(chromedp.CSS(`#state`)), has("by ci-shop, schedule nightly"))
	// who is told
	w.deaf.Store(true)
	step("no rules", chromedp.Navigate(w.url), chromedp.Click(chromedp.CSS(`td a[href^="/voyages/"]`)), has("No rules: no notifications are sent"), chromedp.Click(chromedp.CSS(`a[href^="/rules/new"]`)), chromedp.WaitVisible(chromedp.CSS(`input[value=waiting]:checked`)))
	shot("rule")
	step("an address of elsewhere", chromedp.SetValue(chromedp.CSS(`select[name=channel]`), "mail"), chromedp.SendKeys(chromedp.CSS(`textarea[name=addresses]`), "ops@evil.example"), chromedp.Click(chromedp.CSS(`main form button`)), has("sends to example.org only"))
	step("a rule", chromedp.SetValue(chromedp.CSS(`textarea[name=addresses]`), "ops@example.org"), chromedp.Click(chromedp.CSS(`main form button`)), chromedp.WaitVisible(chromedp.CSS(`button[hx-post$="/test"]`)), has("none"))
	step("its test fails", chromedp.Click(chromedp.CSS(`button[hx-post$="/test"]`)), has("it did not answer in time"))
	shot("rules")
	w.deaf.Store(false)
	if _, err := db.Exec(t.Context(), `UPDATE sidera_serve.notices SET next_at = now() WHERE account = $1`, w.account); err != nil {
		t.Fatal(err)
	}
	step("and is tried again", chromedp.WaitVisible(chromedp.CSS(`#rules .badge-success`)))
	step("the channels", chromedp.Click(chromedp.CSS(`.app-nav a[href="/notices"]`)), has("the addresses in the rule, limited to example.org"))
	shot("notices")
	step("the menu", chromedp.Click(chromedp.CSS(`.user-menu summary`)))
	shot("menu-light")
	step("the menu closes", chromedp.Click(chromedp.CSS(`.user-menu summary`)))
	dark := chromedp.CSS(`#theme-switch`)
	step("dark", chromedp.Click(chromedp.CSS(`.user-menu summary`)), chromedp.Click(dark), chromedp.Navigate(w.url+"/audit"), chromedp.WaitVisible(chromedp.CSS(`html[data-theme=dark]`)),
		chromedp.Click(chromedp.CSS(`.user-menu summary`)), chromedp.WaitVisible(chromedp.CSS(`#theme-switch[aria-checked=true]`)))
	shot("audit")
	shot("menu-dark")
	step("as the system again", chromedp.Click(dark), chromedp.Navigate(w.url+"/audit"), chromedp.WaitVisible(chromedp.CSS(`html:not([data-theme])`)))
	if len(complaints) > 0 {
		t.Errorf("the browser complains:\n%s", strings.Join(complaints, "\n"))
	}
}
