# Moving from File Browser

File Browser v2 was archived in 2026 and gets no more security fixes. This guide helps you to move without giving
anyone more access than before. The first two steps are useful whichever program you choose.

## 1. Look at what you have

Stop File Browser, copy its database, and run the [check](check.md) on the copy:

```sh
cp filebrowser.db copy.db
shelflatch-check copy.db > before.txt
```

Look for users with a folder other than `/`, users with rules, rules for everyone, and share links. These are the
things that keep people out of folders, so they are what you must compare after the move. Keep `before.txt`
private: it holds names and folders.

## 2. Choose where to go

| You want | Consider |
|---|---|
| The same users, limits and share links, and little else | The Shelflatch server, when it is released |
| Search, thumbnails, single sign-on, or more than one source | [FileBrowser Quantum](https://github.com/gtsteffaniak/filebrowser), which is active and has many more functions |
| To stay for now | Keep File Browser off the internet, behind a VPN |

The Shelflatch server is **not released yet**. An AI coding agent wrote it, and no independent person has reviewed its
security. Do not use it for files that matter until then. The check in step 1 is separate and only reads.

Whichever you choose, log in as one limited user after the move, and try to open a folder that this user must not see.

## 3. Move to the Shelflatch server

For now this is for testing, on a copy of your files.

1. Keep a backup of `filebrowser.db`. Shelflatch reads it and does not change it.
2. Try the import. Nothing is written:

   ```sh
   shelflatch import --from filebrowser.db --dry-run
   ```

3. Read "Not carried over" and "Needs your decision" at the end.
4. With Docker, change the image line and keep the other lines. If you mount only the single file `/database.db`, add
   a folder for the new data, or Shelflatch refuses to start and shows the line to add:

   ```yaml
   volumes:
     - ./shelflatch:/database
   ```

5. Start it. Users log in with their old passwords, and old share links open at the same address.
6. Test as a limited user, as described above.

## Go back

Stop Shelflatch and start File Browser with its old database. Files that people changed meanwhile stay changed. New
users, passwords and share links made in Shelflatch are not in the old database.
