# Security

No person outside the project has reviewed this code yet. It was written by an AI coding agent, and a second
agent then tried to break it.

## Reporting a problem

Once the repository is public: use "Report a vulnerability" on its Security page. Please do not open a
public issue.

## Design

- **One gate.** Only `internal/vfs` opens users' files, and a test fails if the web code imports file
  functions. Each action is checked against the address asked for and the real place it leads to, after
  links are followed. Either one can refuse.
- **Folders are checked whole.** Moving, copying or deleting a folder that holds something off limits is
  refused. Zip files leave such things out.
- **Sessions live on the server.** Only a hash of the ID is stored. Changing a password, permissions,
  folder or rules, or deleting the user, ends their sessions at once.
- **Links follow their owner.** Every visit checks what the owner may do now.
- **Uploaded files are not trusted.** HTML and SVG are never shown as pages, and other files
  are sent with a policy that blocks scripts. PDF files open in the browser's own viewer, outside the sandbox.
- **The server's own files are off limits.** Its database, config file, certificate, key and log cannot be seen,
  changed or created by any user. That includes the places where a config file would be found at the next start.
- **Known flaws in Go and in the libraries** are looked for on every push and once a week.
- **Moving never adds access.** If a user's old settings are unclear, that user is imported switched off.

## Known limits

- Anyone with write access to the disk outside Shelflatch can change files at any time. Checks and
  actions happen under one lock, which protects against other Shelflatch users, not against other programs.
- Hard links are not detected: a second name for a denied file, made outside Shelflatch, is another file.
- Anyone who may upload can fill the disk. There are no quotas.
- With `--insecure-no-auth`, a hostile website open in a browser on the same network could reach the server
  (DNS rebinding). Use that switch only behind a proxy that checks the visitor.
- One lock guards all file changes. A slow network disk under the served folder can make everyone wait.
- If the server is killed during a copy or a move, a hidden file named `.shelflatch-...` can stay behind and use space.
- Someone who fails to log in on purpose can block new logins to an account for 15 minutes from places where its
  owner has not logged in since the server started.
- Login limits are kept in memory and start again when the server does.
