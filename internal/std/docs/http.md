# http.get

Reads a URL from the controller.

It sends a GET, which changes nothing, so it runs in a simulation too. The controller must reach the address: for one that only the hosts can reach, run a script with cmd.query there. JSON comes back as text: json.decode reads it.

It follows up to ten redirects, never from https to http, and the secrets stay with the host that the course named. Certificates are checked, against those of the system or against ca or ca_pem. The answer is at most 4 MiB.

Fails:
  With http when there is no answer, a certificate is not trusted or a redirect is refused. With http_status when the status is not in ok_codes, by default 200 to 299; the error has the start of the answer. With too_large for a longer answer.

Example:
  health = json.decode(http.get(url = "https://shop.example.com/health", ca = "pki/ca.crt").out.body)

# http.request

Sends a request from the controller, with any method.

It is for the API of a service that has no plugin. It counts as a change each time and does not run in a simulation, so read the state with http.get first, and send only what is missing. It is not tried again when it fails. What holds a secret goes in secret_headers, secret_body or password, and is masked everywhere; the certificates and the redirects are as in http.get.

Fails:
  With http when there is no answer: the request may have been carried out all the same. With http_status when the status is not in ok_codes, and with too_large for an answer above 4 MiB.

Example:
  http.request(url = "https://shop.example.com/api/items", method = "PUT", headers = {"Content-Type": "application/json"}, body = json.encode({"name": "lamp"}), user = "admin", password = secret("env:SHOP_PASSWORD"))
