AT_LOAD = template.render(src = "files/app.conf.tmpl", name = "load", opts = {}, cmd = "true")

def render(**data):
    return template.render(src = "files/app.conf.tmpl", **data)

def escape():
    return template.render(src = "../../secret")
