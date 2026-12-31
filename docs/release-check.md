**See who may open what in your old File Browser database, before you move.**

File Browser v2 is archived. This small program lists what its database holds: the folder of each user, the
permissions, the rules and the share links. Use it before you move to any other program, and compare afterwards.

- It opens the database read-only, writes nothing and does not use the network.
- `--hide-names` prints only numbers and fixed words, so that you can share the result.
- [How to get it and run it](https://github.com/tfb414/shelflatch/blob/main/docs/check.md)
- [Tell us what it found](https://github.com/tfb414/shelflatch/issues/new?template=check-report.yml)

| Computer | File |
|---|---|
| Most Linux servers, Intel or AMD | `shelflatch-check-linux-amd64.tar.gz` |
| Raspberry Pi and other ARM, 64-bit | `shelflatch-check-linux-arm64.tar.gz` |
| Older ARM, 32-bit | `shelflatch-check-linux-arm.tar.gz` |
| Mac with Apple Silicon | `shelflatch-check-darwin-arm64.tar.gz` |
| Mac with Intel | `shelflatch-check-darwin-amd64.tar.gz` |

**Tested:** databases from File Browser v2.12.0 and v2.63.23, on Linux (Intel) and Mac (Apple Silicon). The
Intel Mac file was run on Apple Silicon only. The ARM Linux files are built but have not been run.

This release holds only the check. The Shelflatch server is in the same repository, but it is not released: no
independent person has reviewed its security yet.

An AI coding agent, Claude, wrote the code, the tests and these pages.
