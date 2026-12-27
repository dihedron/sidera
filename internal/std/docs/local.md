# local.read

Reads a text file of the project.

The path starts at the root of the project; in a module from Git, at the root of that module. The text is an ordinary string and is not masked: for a secret use secret("file:PATH"), which is read only when an operation needs it. The file is at most 16 MiB.

Fails:
  With local_file when there is no such file, or it is too large.

Example:
  conf = local.read(src = "shop/shop.conf").out.content

# local.write

Makes sure that a file of the project has the given text.

It is for what a course finds out and people or other courses read later, such as a fleet file. Missing directories are made, and the file takes its place in one step. A file that is there and differs is somebody's work: it is replaced only with overwrite. It never writes outside the project. The text is not masked, so it is no place for a secret.

Fails:
  With local_file when a different file is there and overwrite is not set, when the path leads out of the project, or when it cannot be written.

Example:
  local.write(dest = "fleet.json", content = json.encode({"hosts": hosts}), overwrite = True)

# local.ssh_key

Keeps an Ed25519 key pair for SSH in the project.

It makes the pair if it is missing, and never replaces a private key. The public key is in dest.pub; if that is missing it is made again from the private one. A key that others can read has its mode set to 0600. Only the public key comes back to the course. A key with a passphrase is kept as it is.

Keep the private key out of Git: put its directory in .gitignore.

Fails:
  With local_file when dest holds something else than a private key, or dest.pub is the public key of another one; nothing is replaced.

Example:
  key = local.ssh_key(dest = "keys/shop", comment = "shop").out.public_key

# local.password

Keeps a random password in a file of the project.

It makes the file if it is missing, with letters and digits only, and never replaces it, whatever its length, as somebody may have chosen it. A file that others can read has its mode set to 0600. The password does not come back to the course: operations take it with secret("file:DEST").

Keep the file out of Git: put its directory in .gitignore.

Fails:
  With invalid_argument for a length outside 16 to 128, and with local_file when the file cannot be read or written.

Example:
  local.password(dest = "secrets/postgres", length = 40)

# local.ca

Keeps a certificate authority in the project: a key and its certificate.

The key, in dest.key, is made if it is missing and never replaced. The certificate, in dest.crt, is made for that key, and made again when less than a third of its life is left, which hosts that trust the old one must then be given. A CA of your own can be put there instead; one that another CA signed is used, but not renewed.

Keep the key out of Git: put its directory in .gitignore. Whoever has it can pose as any host that trusts the CA.

Fails:
  With local_file when the certificate is there without its key, or the two do not belong together. With precondition when the CA there has another name, or has ended and another CA signed it. Nothing is replaced.

Example:
  ca = local.ca(dest = "pki/ca", name = "shop CA").out.certificate

# local.certificate

Keeps a certificate in the project, for a server or a client, that a CA of the project signs.

The host makes its own key pair and gives only the public key, so that no private key ever travels. The names and the addresses come from the course, not from the host. The certificate stays as long as it says what is asked and more than a third of its life is left; then it is made again, and the course sends the new one to the host. It never lasts longer than the CA.

Fails:
  With precondition when local.ca has not made the CA, when the CA has ended, or when another CA signed the certificate that is there; remove that file to have a new one. With invalid_argument for a public key that is not ECDSA, Ed25519 or RSA from 2048 bits, or for a name or address that is none.

Example:
  crt = local.certificate(dest = "pki/%s.crt" % h.name, ca = "pki/ca", public_key = pem, name = h.name, addresses = [h.address]).out.certificate
