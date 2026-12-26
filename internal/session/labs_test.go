package session

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ursus161/shellcamp/internal/daemon"
	"github.com/ursus161/shellcamp/internal/sandbox"
	"github.com/ursus161/shellcamp/internal/sandbox/docker"
	"github.com/ursus161/shellcamp/internal/sandbox/native"
	"github.com/ursus161/shellcamp/internal/testdb"
)

// solutions are what a student types for each step of seed/seed.sql and labs/runtime.sql.
var solutions = map[string][]string{
	"first-steps": {
		`pwd > ~/where.txt`,
		`mkdir projects`,
		`cd projects; touch notes.txt`,
	},
	"file-permissions": {
		`echo 'echo hello' > ~/hello.sh`,
		`chmod u+x ~/hello.sh`,
	},
	"links": {
		`echo hello > a.txt; ln a.txt hard.txt`,
		`ln -s a.txt soft.txt`,
		`rm a.txt`,
	},
	"find-and-grep": {
		`find /etc -name '*.conf' > ~/conf.txt`,
		`find /usr/bin -type f -size +1M > ~/big.txt`,
		`grep -v nologin /etc/passwd > ~/shells.txt`,
	},
	"archives": {
		`mkdir site; touch site/index.html; tar -czf site.tar.gz site`,
		`tar -tzf site.tar.gz > list.txt`,
		`mkdir backup; tar -xzf site.tar.gz -C backup`,
	},
	"shell-scripts": {
		`echo 'echo "Hello $1"' > greet.sh`,
		`echo 's=0; for n in "$@"; do s=$((s + n)); done; echo $s' > sum.sh`,
		`echo '[ -e "$1" ] || exit 3' > exists.sh`,
	},
	"users-and-groups": {
		`useradd -m maria`,
		`groupadd devs; usermod -aG devs maria`,
		`mkdir /srv/devs; chgrp devs /srv/devs; chmod 770 /srv/devs`,
	},
	"processes": {
		`echo $$ > ~/shell.pid`,
		`sleep 1000 &`,
		`ps -o ppid= -p $! | tr -d ' ' > ~/parent.pid`,
		`nice -n 10 sleep 2000 &`,
		`(sleep 3000 &)`,
	},
	"signals": {
		`sleep 1000 & sleep 0.2; kill -STOP $!`,
		`kill -CONT %1`,
		`echo 'trap "echo caught >> ~/signals.log" USR1; while :; do sleep 0.1; done' > ~/trap.sh; bash ~/trap.sh & sleep 0.5; kill -USR1 $!`,
		`bash -c 'trap "" TERM; exec sleep 4000' & sleep 0.2; kill $!`,
		`kill -KILL $!; wait $!; echo $? > ~/status`,
	},
	"pipes": {
		`grep nologin /etc/passwd | wc -l > ~/nologin`,
		`cut -d: -f7 /etc/passwd | sort | uniq -c | sort -rn > ~/shells`,
		`mkfifo ~/queue`,
		`cat ~/queue > ~/received & echo hello > ~/queue`,
	},
	"file-descriptors": {
		`ls /etc/passwd /missing > ~/out 2> ~/err`,
		`ls /etc/passwd /missing > ~/both 2>&1`,
		`exec 3> ~/log; echo one >&3`,
		`rm ~/log; cat /proc/$$/fd/3 > ~/rescued`,
	},
	"memory": {
		`cat /proc/$$/maps > ~/maps`,
		`getconf PAGE_SIZE > ~/page`,
		`perl -e '$x = "a" x 60_000_000; sleep 1000' &`,
		`(ulimit -v 50000; perl -e '$x = "a" x 100_000_000') 2> ~/limit`,
	},
	"strace": {
		`strace -o ~/ls.trace ls /etc`,
		`strace -c -o ~/summary ls /etc`,
		`echo 'cat /root/.$(echo frperg | tr a-z n-za-m) 2>/dev/null' > ~/app; touch $(strace -f -e trace=openat bash ~/app 2>&1 | grep -o '/root/\.[a-z]*' | tail -1)`,
		`sleep 1000 & sleep 0.2; timeout 1 strace -o ~/attach.trace -p $!`,
	},
	"namespaces": {
		`unshare --user id -u > ~/nobody`,
		`unshare --map-root-user --uts sh -c 'hostname lab; sleep 1000' &`,
		`unshare --map-root-user --pid --fork sh -c 'echo $$' > ~/pid`,
		`unshare --map-root-user --mount sh -c 'mount -t tmpfs none /mnt; touch /mnt/inside; sleep 2000' &`,
	},
}

// TestLabs types the solutions into a real sandbox and verifies each step,
// before and after. $SHELLCAMP_LABS is the driver: docker or native (as root,
// after make build). Both need ubuntu-base:24.04 and ubuntu-syslab:24.04 (with strace).
func TestLabs(t *testing.T) {
	var d sandbox.Driver
	var err error
	switch os.Getenv("SHELLCAMP_LABS") {
	case "docker":
		d, err = docker.New("none")
	case "native":
		state, _ := os.MkdirTemp("", "shellcamp-labs")
		t.Cleanup(func() { os.Remove(state) })
		d, err = native.New("/var/lib/shellcamp/images", state, "../../bin/shellcamp-init", "/sys/fs/cgroup")
	default:
		t.Skip("SHELLCAMP_LABS is not set")
	}
	if err != nil {
		t.Fatal(err)
	}
	srv := daemon.New(d, 10, 4)
	t.Cleanup(func() { srv.DestroyAll(context.Background()) })
	w := serve(t, testdb.New(t), srv)
	for _, f := range []string{"seed/seed.sql", "labs/runtime.sql", "labs/runtime.sql"} {
		sql, err := os.ReadFile("../../" + f)
		if err != nil {
			t.Fatal(err)
		}
		if sdb, err := w.s.repo.db.DB(); err != nil {
			t.Fatal(err)
		} else if _, err := sdb.Exec(string(sql)); err != nil { // not gorm: ? is a placeholder there
			t.Fatal(f, err)
		}
	}
	var labs []struct {
		ID   int
		Slug string
	}
	w.s.repo.db.Raw("SELECT id, slug FROM labs").Scan(&labs)
	if len(labs) != len(solutions) {
		t.Fatalf("%d labs, %d solutions", len(labs), len(solutions))
	}
	for _, lab := range labs {
		t.Run(lab.Slug, func(t *testing.T) {
			w := &world{t, nil, w.d, w.s, w.url}
			var user int
			name := strings.ReplaceAll(lab.Slug, "-", "_")
			w.s.repo.db.Raw("INSERT INTO users (username, email, password_hash) VALUES (?, ?, '!') RETURNING id", name, name).Scan(&user)
			id := w.start(user, lab.ID)
			defer w.call(204, user, "DELETE", "/sessions/"+id)
			ws := w.dial(user, id)
			out := make(chan []byte, 1000)
			go func() {
				for {
					typ, p, err := ws.Read(t.Context())
					if err != nil {
						return
					}
					if typ == websocket.MessageBinary {
						out <- p
					}
				}
			}()
			steps := w.call(200, user, "GET", "/sessions/"+id).Steps
			if len(steps) != len(solutions[lab.Slug]) {
				t.Fatalf("%d steps, %d solutions", len(steps), len(solutions[lab.Slug]))
			}
			var r reply
			verify := func(step Step) reply {
				w.s.verified.Clear() // no rate limit here
				return w.call(200, user, "POST", "/sessions/"+id+fmt.Sprintf("/steps/%d/verify", step.ID))
			}
			for i, step := range steps {
				if r = verify(step); r.Passed {
					t.Errorf("step %d passes with nothing done", i+1)
				}
				ws.Write(t.Context(), websocket.MessageBinary, []byte(solutions[lab.Slug][i]+"\r"))
				for start := time.Now(); !r.Passed; r = verify(step) {
					if time.Since(start) > 10*time.Second {
						for len(out) > 0 {
							t.Logf("%s", <-out)
						}
						t.Fatalf("step %d: %+v", i+1, r.Results)
					}
					time.Sleep(200 * time.Millisecond)
				}
			}
			if !r.LabCompleted {
				t.Error("the lab is not completed")
			}
		})
	}
}
