# Shelflatch

**See who may open what in your old File Browser database, before you move.**

File Browser v2 was archived in 2026 and gets no more security fixes. If you still run it for a family or a team,
its database holds folder limits, rules and share links that keep people out of files. `shelflatch-check` lists
them, so that you can compare after the move, whichever program you choose.

```
$ shelflatch-check copy.db
  reader
    folder  /team
    may     download

  ruled
    folder  / (everything)
    may     create, rename, modify, delete, share, download
    rule    deny /private
    rule    allow /private/open
    links   1
```

It opens the file read-only, writes nothing and does not use the network. With `--hide-names` it prints only numbers,
which you can share.

- **[Download it and run it](docs/check.md)**
- [Moving from File Browser](docs/moving.md): the whole move, step by step
- [Tell us what it found](https://github.com/tfb414/shelflatch/issues/new?template=check-report.yml)

An AI coding agent, Claude, wrote this code, the tests and these pages. tfb414 directs the project.

---

# The server (in development)

> **Do not use the server for files that matter yet.** It has no downloads and no published image. No person outside
> the project has reviewed its security code. If you know Go or web security and want to review it, please
> [open an issue](https://github.com/tfb414/shelflatch/issues). Start with [SECURITY.md](SECURITY.md).

**Your files in a web browser, from one small program. It can take over from File Browser.**

![A folder in Shelflatch](docs/images/files.png)

The server is for people who still run File Browser for themselves, a family or a small team. It reads the old
`filebrowser.db`: the same users log in with the same passwords, see the same folders with the same
limits, and old share links keep working. It also works without an old install.

Try it from a checkout, with [Go](https://go.dev/dl/) 1.21 or newer (it downloads the exact Go version it needs, 1.26.12, by itself):

```sh
go run ./cmd/shelflatch -r /path/to/a/folder
```

Open http://127.0.0.1:8080 and log in as `admin` with the password it prints.

## What it does

- Browse, upload, download, rename, move, copy, delete, and download folders as zip.
- Uploads continue after a lost connection. Whole folders work too.
- Shows pictures, video, sound, PDF and text, and edits text.
- Links for sharing, with a password and an end date if you want.
- Several people, each with a folder, permissions and rules.
- See where you are logged in and end any session at once. An admin can do it for everyone.
- Works on a phone, light and dark.
- No telemetry and no index of your files. It never runs commands.

**What it does not do:** thumbnails, search, two-factor login, OIDC, LDAP, WebDAV, a trash folder. If you
need these, [FileBrowser Quantum](https://github.com/gtsteffaniak/filebrowser) is active and has many
more features.

## Moving from File Browser

First look at what would carry over. This changes nothing:

```sh
go run ./cmd/shelflatch import --from /path/to/filebrowser.db --dry-run
```

It lists each user, folder, permission and rule, then everything that will **not** carry over. Stop File
Browser before you run it, because it locks its database.

Then start Shelflatch with your old flags, `FB_` variables or JSON config file:

```sh
go run ./cmd/shelflatch -r /path/to/files -d /path/to/filebrowser.db
```

The old database is only read. Shelflatch keeps its own data in `shelflatch.db` beside it, so going back
means starting the old program again. Changes you made in the meantime stay in Shelflatch.

What changes:

- Hooks and the command runner are gone, and so is signup. Links that lead out of a folder stop working.
- A direct address that skipped a link's password now asks for the password.
- If the old server had login switched off, Shelflatch does not start until you add
  `--insecure-no-auth`. For login by a proxy header, add `--trusted-proxy` with the proxy's address.
- Shelflatch's own files, its database, config file, certificate, key and log, are hidden and cannot be
  uploaded or replaced, even if they are in the served folder.
- Some actions are refused that the original allowed. For example, a rule can no longer be avoided with a
  symbolic link or, on a disk that ignores case, another spelling. The full list is in
  [`testdata/stricter.txt`](testdata/stricter.txt).

### How this was checked

`scripts/parity.sh` runs the real File Browser v2.63.23 and Shelflatch side by side on the same files
and a made-up database, tries every action as each of 11 users, and compares the answers and the files
on disk. Last full run, on macOS: 23,005 checks. Shelflatch allowed nothing that the original refused.
It refused 3,204 things that the original allowed, all for the listed reasons. This shows that the two
agree on that test set. It does not prove that there are no security bugs. Two were found later that this
test could not see: a config file that a user could upload into the served folder, and a race in which a zip
could include a folder that is off limits. Both are fixed and have their own tests.

Databases made by File Browser v2.12.0, v2.16.0, v2.22.1, v2.31.2, v2.42.1 and v2.52.0 were also taken
over: two users, a folder limit, a rule and two links each. The passwords, limits and links worked.

### Docker

There is no published image yet: build it with `docker build -t shelflatch .`. The image uses
the same folders, port and user as the original, so a compose file needs a new image line. If your
compose file mounts only the single file `/database.db`, it needs one more line so that Shelflatch's own
data is kept. Without it, Shelflatch refuses to start and prints the line to add.

### Behind a reverse proxy

Pass the `Host` and `X-Forwarded-Proto` headers on unchanged. Name the proxy with `--trusted-proxy`, so that
the limit on failed logins counts each visitor and not the proxy. Uploads are sent in pieces of 8 MB. If the
proxy allows less, as nginx does with its standard 1 MB, the pieces get smaller by themselves.

## Settings

| Flag | Variable | |
|---|---|---|
| `-r`, `--root` | `SHELFLATCH_ROOT` | folder to serve |
| `-a`, `--address` | `SHELFLATCH_ADDRESS` | `127.0.0.1` unless set; `0.0.0.0` for the whole network |
| `-p`, `--port` | `SHELFLATCH_PORT` | `8080` unless set |
| `-b`, `--baseURL` | `SHELFLATCH_BASE_URL` | path prefix behind a reverse proxy |
| `-t`, `-k` | `SHELFLATCH_CERT`, `SHELFLATCH_KEY` | TLS certificate and key |
| `--trusted-proxy` | `SHELFLATCH_TRUSTED_PROXY` | addresses of your reverse proxy |

`shelflatch help` lists the rest. Use HTTPS if anyone reaches it over a network: without it, passwords
travel in plain text. Forgot the admin password? Stop the server and run
`shelflatch user password admin` with the same flags.

## Development

```sh
go test -race ./...        # tests
sh scripts/accept.sh       # the whole trip with curl, with a 200 MB upload and a memory check
sh scripts/parity.sh       # side by side with the original; needs its v2.63.23 program
sh scripts/docker.sh       # builds the image and takes over an old database with it; needs Docker
sh scripts/ui.sh           # the interface in Chrome; see the top of scripts/ui.mjs
```

Measured on an Apple Silicon Mac: the program is 8.1 MB, and used between 16 and 21 MB of memory after a
200 MB upload.

Every push is tested on Linux and macOS. The Docker image is built and run on Linux with an Intel processor; for
ARM it is only built.

**Not tested:** Windows (it compiles), the side-by-side comparison on Linux, a real nginx, Caddy or Traefik, Safari and Firefox, and databases from before File Browser v2.12.0.

Apache-2.0. See [NOTICE.md](NOTICE.md) for third-party code and [SECURITY.md](SECURITY.md) for the
security design. Shelflatch is not affiliated with the File Browser project.
