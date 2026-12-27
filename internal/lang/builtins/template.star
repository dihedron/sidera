"""Text from a template."""

def render(text = "", src = "", **data):
    """Fills in a template.

    The template is Go's text/template: {{.port}} is a value, {{if}} and
    {{range}} are as there, and the Manual lists the functions. It sees the data
    given and nothing else, and a name that is not in the data is an error.

    With a secret among the data, the result is a secret, for an argument such
    as secret_data.

    Args:
      text (string): the template itself, given by position; or
      src (path): the file that has it, in the project or, for a module from
        Git, in its repository. With text, src is a name like any other.
      **data (any): the values, by the name the template has for them.

    Returns:
      string: the text, 1 MiB at most; a secret if there is one in data.

    Fails:
      When the file is not there, the template is malformed, or it names what is
      not in data.

    Example:
      conf = template.render(src = "templates/site.conf.tmpl", name = h.name, port = 80)
      file.content(h, path = "/etc/nginx/conf.d/site.conf", data = conf, _become = True)
    """
