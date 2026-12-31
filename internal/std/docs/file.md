# file.content

Makes sure that a file has the given text.

Give the text as data, or as secret_data when it holds a secret: the diff then only says that the content is new. A file that has the text already is left alone, but for its mode and owner. Otherwise the new file is written next to the old one and takes its place in one step, so that a reader never sees half of it. Mode, owner and group that are not given stay as they are.

With validate a program judges the new file first; it runs only when the content changes, and not in a simulation. The directory must exist: file.directory makes it.

Fails:
  With precondition when the path is a symbolic link or not a regular file, when there is no directory for it, or when another account could change that directory while root writes in it. With permission when the account may not write there, with invalid_content when validate refuses the new file, with concurrent_modification when somebody changed the file in the meantime or it does not have the checksum if_sha256, and with too_large above 16 MiB. The old file stays in all these cases.

Example:
  file.content(h, path = "/etc/motd", data = "Welcome to %s\n" % h.name, mode = "0644", _become = True)

# file.copy

Makes sure that a file of the host is the same as one of the project.

The two are compared by their checksum, so a file that is the same is not sent. A different one is sent next to the old one and takes its place in one step. Mode, owner and group that are not given stay as they are. There is no limit to the size, unless validate is given: then it is 16 MiB.

Fails:
  With local_file when the project has no such file. With precondition when dest is a symbolic link or not a regular file, or when its directory does not exist or could be changed by another account. With permission when the account may not write there, and with invalid_content when validate refuses the new file. The old file stays.

Example:
  file.copy(h, src = "shop/shop.service", dest = "/etc/systemd/system/shop.service", mode = "0644", _become = True)

# file.tree

Makes a directory of the host the same as one of the project, with everything in it.

The host compares the files by their checksum, and only those that differ are sent. Each takes its place in one step, but the tree as a whole does not: to switch all of it at once, use a directory for each release, and file.link. What else is in dest stays, unless delete is set: then it is removed. The diff says how many files and directories are new, differ or go, and names the first 20 of each.

mode is for all files and dir_mode for all directories, dest too. What is not given stays as it is; a new file has 0755 if that of the project is executable and 0644 otherwise, and a new directory 0755. dest itself is made if only it is missing.

As root, all directories must belong to root, and no other account may write in them, as it could lead root elsewhere with a link. For a tree that belongs to another account, make dest with file.directory and give _become the name of that account.

It takes 10000 files and directories, and 1 GiB. For more, use file.unpack.

Fails:
  With local_file when src is no directory, when it has a symbolic link, a special file or a name that cannot be sent, when a file changes while it is sent, and when delete is set and src has no files. With precondition when dest or a path in it is something else than in the project, such as a link in the place of a directory, when another account could change a directory, and with delete when dest is the root directory or one directly below it. With too_large above the limits, with missing_tool without tar, find or xargs, and with concurrent_modification when somebody changed a file in the meantime. A failure may leave a part of the tree changed; a file is always the old one or the new one.

Example:
  file.tree(h, src = "shop/www", dest = "/srv/www", group = "www-data", mode = "0640", dir_mode = "0750", delete = True, _become = True)

# file.directory

Makes sure that a directory is there, with its mode and owner.

What is in a directory that exists already is not touched: file.attrs with recurse does that. With parents the missing directories above it are made too, with the usual mode and owner of the account; the mode and the owner given are for the last one only.

Fails:
  With precondition when something else has that path, when the directory above is missing and parents is not set, or when another account could change it. With permission when the account may not write there.

Example:
  file.directory(h, path = "/srv/shop", mode = "0750", owner = "shop", _become = True)

# file.attrs

Sets the mode and the owner of a file or a directory that exists.

What is not given stays as it is. With recurse it goes through a directory and everything in it, where mode is for files and dir_mode for directories; symbolic links are neither followed nor changed, and other file systems are not entered. The diff says how many paths differ, and names the first 20.

As root, the directories of the tree belong to root while it works, so that nobody can put a link in their place, and go back to their owners at the end. Other accounts cannot write in the tree meanwhile.

Fails:
  With precondition when nothing is at the path, when it is a symbolic link, when recurse is asked for / or for a directory directly below it, or when a file in a tree that others can write has a second name somewhere. With concurrent_modification when another account changed the tree meanwhile: run it again.

Example:
  file.attrs(h, path = "/srv/www", owner = "www-data", mode = "0640", dir_mode = "0750", recurse = True, _become = True)

# file.link

Makes sure that a symbolic link points to the given target.

The target is written in the link as it is, and need not exist. A link that points elsewhere is replaced. A file in its place is replaced only with force, and a directory never.

Fails:
  With precondition when a directory, or a file without force, has that path, or when the directory above is missing or could be changed by another account. With concurrent_modification when another account replaced the link while it was made.

Example:
  file.link(h, path = "/srv/shop/current", target = "/srv/shop/releases/42", _become = True)

# file.absent

Makes sure that nothing is at a path.

A symbolic link is removed, and not what it points to. A directory that is not empty is removed only with recurse, with everything in it: there is no way back. The diff of a simulation names the path, not what is in it.

Fails:
  With invalid_argument for the root directory. With error when a directory is not empty and recurse is not set. With permission when the account may not write in the directory above, and with precondition when another account could change that directory.

Example:
  file.absent(h, path = "/srv/shop/releases/41", recurse = True, _become = True)

# file.stat

Describes what is at a path.

A symbolic link is described itself, and not followed. That nothing is there is an answer, not an error: exists is False and type is "absent". The checksum is computed only with checksum = True, as it reads the whole file.

Example:
  if not file.stat(h, path = "/srv/shop/.ready").out.exists:
      log.info("the shop is not set up", host = h.name)

# file.read

Reads a file of the host into the course.

The content comes as bytes in data and as text in text. It is kept in the logbook of the run only if the course puts it there. For a file that holds a secret, remember that the text is an ordinary string: nothing masks it.

Fails:
  With precondition when there is no such file. With error when it is larger than max_size.

Example:
  version = file.read(h, path = "/srv/shop/VERSION").out.text.strip()

# file.fetch

Copies a file of the host to the controller.

Without dest it goes in the record of the run, under fetch/HOST/PATH, so that the files of several hosts do not meet. With dest, which starts at the root of the project, the course gives each host a name of its own. The copy can be read by its owner only, as the file may hold anything. It counts as a change when the copy is new or different.

Fails:
  With precondition when the host has no such file, with error when it is larger than max_size, and with local_file when the copy cannot be written.

Example:
  file.fetch(h, path = "/var/log/shop.log", dest = "out/%s.log" % h.name)

# file.find

Lists the paths below a directory.

It searches the whole tree, and all the conditions given must hold: the kind (files, unless type says otherwise), the name, the age and the size. The glob is compared with the last part of a path. The paths come back whole and sorted.

Fails:
  With precondition when root is not a directory. With too_large when there are too many paths to bring back: part of a list is never given for the whole. With exit_code when a directory cannot be read.

Example:
  for p in file.find(h, root = "/var/log/shop", glob = "*.gz", older_than_days = 30).out.paths:
      file.absent(h, path = p, _become = True)

# file.tempdir

Makes a private directory, which is removed when the run ends.

It is under /tmp and only the account that runs the operation can enter it. It is removed also when the run fails, unless keep is set. It counts as a change and does not run in a simulation, where its path is unknown.

Example:
  tmp = file.tempdir(h).out.path
  file.copy(h, src = "shop/data.sql", dest = tmp + "/data.sql")

# file.unpack

Unpacks an archive on the host, once.

An archive cannot be compared with a directory, so creates names a path that the archive brings: when it exists nothing is done, and when it is still missing after unpacking the call fails. To unpack a new version, let creates have the version in it.

The archive is src, a file of the project, which is sent and removed afterwards, or host_src, one that is on the host already and is kept. The directory dest is made if it is missing. strip drops leading directories from the names, for tar only.

Fails:
  With invalid_argument when the name does not end like a tar or zip archive. With missing_tool when the host lacks tar, unzip or the tool that decompresses it. With precondition when creates is not there afterwards, when /tmp has no room for the archive, or when another account could change dest. A damaged archive is noticed before anything is written, except for zip.

Example:
  file.unpack(h, src = "dist/shop-42.tar.gz", dest = "/srv/shop/releases/42", creates = "/srv/shop/releases/42/bin/shop", strip = 1, _become = True)

# file.download

Downloads a file to the host.

The checksum says which content is the right one: a file that has it already is not downloaded again, and anything else that arrives is refused. With insecure instead of a checksum any content is accepted, and a file that is there is kept, whatever it holds.

The controller downloads it and passes it on, unless via is "target": then the host does, with curl or wget. secret_headers go with the controller only, so that they never reach the host.

Fails:
  With invalid_argument without sha256 or insecure. With checksum when something else arrives, with http or http_status when the controller cannot get it, with download when the host cannot, and with precondition when dest is not a regular file or its directory is missing. The old file stays.

Example:
  file.download(h, url = "https://example.com/shop-42.tar.gz", dest = "/var/cache/shop-42.tar.gz", sha256 = SHOP_SHA256, _become = True)

# file.line

Makes sure that a text file has a line, or does not have it.

Without match, the line is added unless it is there. With match, the last line that matches is replaced, or the line is added when none does; that is how to change a setting whose old value is not known. A new line goes after the last one that matches after, before the first one that matches before, or at the end; only one of after and before can be given. A line that is there already is not moved. With state = "absent" every line that is the same is removed, and with match those that match too; a file that is not there has nothing to remove.

In a file whose lines all end with CR LF, as on Windows, line and the expressions are compared without the CR, and a new line ends with CR LF too.

The file is read, changed on the controller and put back in one step, if nobody changed it meanwhile. For a file that the course knows in full use file.content.

Fails:
  With precondition when there is no file and neither create nor state = "absent" is set, or when the path is a symbolic link. With invalid_content when validate refuses the result, with concurrent_modification when somebody changed the file in the meantime, and with invalid_argument for a wrong expression, or for both after and before. The old file stays.

Example:
  file.line(h, path = "/etc/ssh/sshd_config", line = "PermitRootLogin no", match = "^#?PermitRootLogin ", validate = ["sshd", "-t", "-f", "{}"], _become = True)
  file.line(h, path = "/etc/ssh/sshd_config", line = "AllowGroups admins", match = "^AllowGroups ", before = "^Match ", _become = True)  # a setting for all, not of a Match block

# file.block

Makes sure that a text file has a block of lines between two markers.

The markers are lines of the file that say where the block begins and ends, so that the next run finds it and replaces it, and the rest of the file is not touched. A new block goes after the last line that matches after, before the first one that matches before, or at the end; only one of after and before can be given. A block that is there already is not moved. An empty block removes the block and its markers. Two blocks in one file need different markers, each with {mark} in it. In a file whose lines all end with CR LF, the block gets the same ends.

Fails:
  With precondition when there is no file and create is not set, when the path is a symbolic link, or when only one of the markers is there, one is there more than once, or they are in the wrong order. With invalid_argument for a wrong expression, or for both after and before. With invalid_content when validate refuses the result, and with concurrent_modification when somebody changed the file in the meantime. The old file stays.

Example:
  file.block(h, path = "/etc/hosts", block = "10.0.0.11 db1\n10.0.0.12 db2", marker = "# {mark} shop", _become = True)

# file.replace

Replaces all that matches a regular expression in a text file.

The expression is one of Go (RE2), and ^ and $ match at every line. In repl, $1 or ${name} is a group. The result must not match in a way that would change it again: such an expression is refused, as every run would report a change. When nothing matches, nothing is done.

In a file whose lines all end with CR LF, the expression does not see the CR, so $ matches at the end of a line, and a newline in repl becomes CR LF.

Fails:
  With precondition when there is no file or the path is a symbolic link. With invalid_argument when the expression is wrong or would change its own result. With invalid_content when validate refuses the result, and with concurrent_modification when somebody changed the file in the meantime. The old file stays.

Example:
  file.replace(h, path = "/etc/shop.conf", regex = "^workers = \\d+$", repl = "workers = 8", _become = True)
