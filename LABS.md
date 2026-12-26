# Writing a lab

A lab is a short text and a list of steps. Each step asks for one thing and has checks that look at the sandbox to see if it was done.

Write it in **My labs > Write a lab**. It starts as a draft that only you and admins see. Start it, solve it, then publish it. Unlisted labs open only with their link, private ones only for you and the classes you give them to. Labs that come with the project are in `seed/seed.sql` and `labs/runtime.sql`.

## Steps

- Ask for a result, not for a command: "Save the output of pwd to ~/where.txt". There is often more than one way.
- Say exact names and paths, the checks look for them.
- One new idea per step, from easy to hard. Later steps can use what the earlier ones left.
- The hint says how, for who is stuck. Not the whole answer.

Instructions can have `code`, **bold**, lists and ``` blocks.

Everyone is root in the sandbox, in `/root`, without network. A session has 256 MB of memory and lasts an hour.

## Checks

A step passes when all of its checks do. In the database they are the JSON of a `CheckRequest` from `proto/shellcamp/shellcamp.proto`:

| Check | Passes when |
|---|---|
| `{"fileExists": {"path": "/root/a"}}` | the file or directory is there |
| `{"fileContains": {"path": "/root/a", "substring": "x"}}` | the file has this text in it |
| `{"userExists": {"name": "maria"}}` | there is such a user |
| `{"groupMember": {"user": "maria", "group": "devs"}}` | the user is in the group |
| `{"processRunning": {"cmdlineContains": "sleep 1000"}}` | a process has this in its command line |
| `{"portListening": {"port": 8080}}` | something listens on this TCP port |
| `{"script": {"source": "test -x /root/run.sh"}}` | the script exits with 0 |

```json
{"checks": [{"fileExists": {"path": "/root/projects"}}, {"fileContains": {"path": "/root/where.txt", "substring": "/root"}}]}
```

Prefer the others to `script`. A script runs inside the sandbox, where the student is root and can fake its result. When you need one:

- it runs with `/bin/sh`, so no `[[ ]]` or `<( )`
- print why it failed, the student sees it: `test -d /root/a || { echo 'no ~/a yet'; exit 1; }`
- it must end quickly and change nothing, people press Verify many times

Check the result, not the history: a student who made the file in another way also did it right.

## Images

Most labs need `ubuntu-base`. Take `ubuntu-syslab` only for strace, mounts or namespaces, it has more rights. For other tools make a new image, see [IMAGES.md](IMAGES.md).

## Labs in the repo

Look labs, categories and images up by slug, not by id, and end inserts with `ON CONFLICT DO NOTHING`, so the file can run again. Then add the solution of each step to `internal/session/labs_test.go`:

```
SHELLCAMP_LABS=docker go test -run TestLabs ./internal/session
```

It starts every lab in a real sandbox, sees that no step passes before it is solved, and that each one passes after.
