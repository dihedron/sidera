package web

import (
	"strings"
	"testing"

	"github.com/dihedron/sidera/internal/serve/store"
)

func TestSchedules(t *testing.T) {
	w := newSite(t)
	v := w.signIn("admin", w.first)
	v.furnish()
	voyage := v.find("/", `href="/voyages/(\d+)"`)
	form := "/voyages/" + voyage + "/schedules/new"
	v.want("no program", 200, "There is no program yet")(v.get(form))
	v.post("/programs", "name", "clock")
	program := v.find(form, `<option value="(\d+)">clock`)
	fields := func(more ...string) []string {
		return append([]string{"name", "nightly", "spec", "30 2 * * *", "zone", "Europe/Rome", "mode", "simulate", "program", program, "params", "size=large", "late", "60"}, more...)
	}
	add := "/voyages/" + voyage + "/schedules"
	v.want("without the role", 422, "grant it the role of operator first")(v.post(add, fields()...))
	v.want("the role", 200, "clock")(v.post("/grants/add", "who", "user "+program, "role", "operator", "on", "account 0"))
	for text, field := range map[string][2]string{
		"choose the program": {"program", ""}, "by how many minutes": {"late", "soon"}, "want the five fields": {"spec", "@daily"}, "want its name": {"zone", ""}, "want NAME=VALUE": {"params", "size"},
	} {
		v.want(text, 422, text)(v.post(add, fields(field[0], field[1])...))
	}
	v.want("add", 200, "30 2 * * *")(v.post(add, fields()...))
	v.want("the program has it", 200, "nightly")(v.get("/programs/" + program))
	n := v.find("/voyages/"+voyage, `href="/schedules/(\d+)/edit"`)
	v.want("the form has its values", 200, "size=large")(v.get("/schedules/" + n + "/edit"))
	v.want("change", 200, "0 4 * * *")(v.post("/schedules/"+n, fields("spec", "0 4 * * *")...))
	v.want("off", 200, ">off<")(v.post("/schedules/" + n + "/off"))
	v.want("on", 200, "Turn off")(v.post("/schedules/" + n + "/on"))
	v.want("nonsense", 404, "no such thing")(v.post("/schedules/" + n + "/explode"))
	v.want("no such schedule", 404, "no such thing")(v.get("/schedules/0/edit"))
	v.want("not a number", 404, "no such thing")(v.post("/schedules/x/off"))

	v.want("the next times", 200, "02:30 CE")(v.get("/schedules/times?spec=30+2+*+*+*&zone=Europe/Rome"))
	v.want("nothing yet", 200, "appear here")(v.get("/schedules/times?spec=&zone=UTC"))
	if status, body := v.get("/schedules/times?spec=<b>&zone=UTC"); status != 200 || !strings.Contains(body, "want the five fields") || strings.Contains(body, "<b>") {
		t.Errorf("%d %s", status, body)
	}

	// who sees the voyage sees its schedules, and no way to change them
	v.want("bob", 200, "bob")(v.post("/users", "name", "bob", "password", "first of bob's passwords"))
	id := v.find("/people", `<option value="user (\d+)">bob`)
	v.want("a viewer", 200, "bob")(v.post("/grants/add", "who", "user "+id, "role", string(store.Viewer), "on", "account 0"))
	bob := w.signIn("bob", "first of bob's passwords")
	if status, body := bob.get("/voyages/" + voyage); status != 200 || !strings.Contains(body, "nightly") || strings.Contains(body, "/schedules/") {
		t.Errorf("a viewer sees: %d\n%s", status, body)
	}
	bob.want("the form", 403, "not allowed")(bob.get(form))
	bob.want("the form to change", 403, "not allowed")(bob.get("/schedules/" + n + "/edit"))
	bob.want("add", 403, "not allowed")(bob.post(add, fields("name", "mine")...))
	bob.want("change", 403, "not allowed")(bob.post("/schedules/"+n, fields()...))
	bob.want("remove", 403, "not allowed")(bob.post("/schedules/" + n + "/remove"))

	v.want("remove", 200, "it runs when somebody asks")(v.post("/schedules/" + n + "/remove"))
}
