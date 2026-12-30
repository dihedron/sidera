"""A webhook for the notices of the soak (.specs/sidera-serve-notices.md): it
checks each message as any receiver should, and fails at random."""

import base64
import hashlib
import hmac
import http.server
import json
import ssl
import threading
import time


class Hook:
    """Listens at an address with TLS. dice says what goes wrong: some messages
    are refused, and some get no answer until the sender has given up."""

    def __init__(self, address, certificate, key, secret, dice):
        self.key, self.dice = base64.b64decode(secret), dice
        self.lock = threading.Lock()
        self.got = {}  # ID of a message -> how many times it was accepted
        self.refused, self.wrong = 0, []
        hook = self

        class Handler(http.server.BaseHTTPRequestHandler):
            timeout = 30

            def do_POST(self):
                body = self.rfile.read(int(self.headers["Content-Length"]))
                code = hook.take(self.headers, body, time.time())
                if code == 0:
                    time.sleep(12)  # longer than a sender waits
                    return
                self.send_response(code)
                self.end_headers()

            def log_message(self, *_):
                pass

        class Server(http.server.ThreadingHTTPServer):
            daemon_threads = True

            def handle_error(self, *_):
                pass  # a sender that was killed

        self.server = Server(address, Handler)
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(certificate, key)
        # the handshake belongs to the thread of the request: nobody holds up the others
        self.server.socket = context.wrap_socket(self.server.socket, server_side=True, do_handshake_on_connect=False)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def take(self, headers, body, now):
        """The status for a message; 0 for no answer."""
        i, at = headers["webhook-id"], headers["webhook-timestamp"]
        want = hmac.new(self.key, f"{i}.{at}.".encode() + body, hashlib.sha256).digest()
        with self.lock:
            if headers["webhook-signature"] != "v1," + base64.b64encode(want).decode() or abs(now - int(at)) > 60:
                self.wrong.append(f"a message whose signature or time is wrong: {i} at {at}")
                return 401
            if json.loads(body)["version"] != 1:
                self.wrong.append(f"a message of another version: {i}")
                return 400
            luck = self.dice.random()
            if luck < 0.3:
                self.refused += 1
                return 0 if luck < 0.05 else 503
            self.got[i] = self.got.get(i, 0) + 1
            return 204
