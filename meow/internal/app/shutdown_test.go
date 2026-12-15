package app

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"walkie/internal/upkeep"
)

// daemonExitRig records what a daemon exit does, in order, with fakes for every outside effect.
type daemonExitRig struct {
	mu     sync.Mutex
	steps  []string
	exited chan int
	// intake is closed when the exit closes the intake, its first step.
	intake chan struct{}
}

func (r *daemonExitRig) note(step string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, step)
}

func (r *daemonExitRig) record() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.steps...)
}

// newDaemonExitRig is a daemon exit over a live inbound worker, with the given budget.
func newDaemonExitRig(t *testing.T, budget time.Duration) (*daemonExitRig, *daemonExit) {
	t.Helper()
	r := &daemonExitRig{exited: make(chan int, 4), intake: make(chan struct{})}
	var intakeOnce sync.Once
	d := &daemonExit{
		budget: budget,
		closeIntake: func() {
			r.note("intake")
			intakeOnce.Do(func() { close(r.intake) })
		},
		in:    newInbound(),
		posts: &sync.WaitGroup{},
		cleanup: []func(){
			func() { r.note("probe") },
			func() { r.note("inhibitor") },
			func() { r.note("lid") },
			func() { r.note("activation") },
		},
		exit: func(code int) {
			r.note("exit")
			r.exited <- code
		},
	}
	return r, d
}

// waitExit is the exit code, or a failure when no exit came in time.
func (r *daemonExitRig) waitExit(t *testing.T) int {
	t.Helper()
	select {
	case code := <-r.exited:
		return code
	case <-time.After(5 * time.Second):
		t.Fatalf("no exit; steps %v", r.record())
		return 0
	}
}

// cleanedUp says every cleanup step ran, after the intake closed and before any exit.
func cleanedUp(steps []string) bool {
	want := []string{"intake", "probe", "inhibitor", "lid", "activation"}
	at := 0
	for _, s := range steps {
		if at < len(want) && s == want[at] {
			at++
		}
		if s == "exit" && at < len(want) {
			return false
		}
	}
	return at == len(want)
}

func TestEveryDaemonExitRunsTheCleanup(t *testing.T) {
	cases := []struct {
		name string
		// fire starts the exit; it returns the error the way in gave back, when it returns.
		fire     func(t *testing.T, s *server, d *daemonExit, signals chan os.Signal, expired chan time.Time) error
		code     int // -1 means the way in returns instead of exiting
		wantErr  error
		pairing  bool
		expiries int
	}{
		{"stop signal", func(_ *testing.T, _ *server, _ *daemonExit, signals chan os.Signal, _ chan time.Time) error {
			signals <- syscall.SIGTERM
			return nil
		}, 1, nil, false, 0},
		{"pairing expiry", func(_ *testing.T, _ *server, _ *daemonExit, _ chan os.Signal, expired chan time.Time) error {
			expired <- time.Now()
			return nil
		}, 1, nil, true, 1},
		{"wrong account", func(_ *testing.T, s *server, d *daemonExit, _ chan os.Signal, _ chan time.Time) error {
			d.in.put(func() { s.onPaired("999") })
			return nil
		}, 1, nil, false, 0},
		{"logout", func(_ *testing.T, s *server, d *daemonExit, _ chan os.Signal, _ chan time.Time) error {
			d.in.put(s.onLoggedOut)
			return nil
		}, 1, nil, false, 0},
		{"quit request", func(_ *testing.T, _ *server, d *daemonExit, _ chan os.Signal, _ chan time.Time) error {
			return d.afterServe(nil)
		}, -1, nil, false, 0},
		{"error return", func(_ *testing.T, _ *server, d *daemonExit, _ chan os.Signal, _ chan time.Time) error {
			return d.afterServe(errBoom)
		}, -1, errBoom, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := newTestServer(t)
			r, d := newDaemonExitRig(t, time.Second)
			signals := make(chan os.Signal, 1)
			expired := make(chan time.Time, 1)
			expiries := 0
			wireExits(s, d, signals)
			if tc.pairing {
				d.watchPairing(make(chan struct{}), expired, func() {}, func() { expiries++ })
			}
			err := tc.fire(t, s, d, signals, expired)
			if tc.code >= 0 {
				if code := r.waitExit(t); code != tc.code {
					t.Fatalf("exit code %d, want %d", code, tc.code)
				}
			} else if !errors.Is(err, tc.wantErr) {
				t.Fatalf("returned %v, want %v", err, tc.wantErr)
			}
			if steps := r.record(); !cleanedUp(steps) {
				t.Fatalf("steps %v, want the intake closed and every cleanup step before any exit", steps)
			}
			if tc.code < 0 && len(r.exited) != 0 {
				t.Fatalf("a returning way in exited by itself")
			}
			if expiries != tc.expiries {
				t.Fatalf("expiry notice ran %d times, want %d", expiries, tc.expiries)
			}
		})
	}
}

var errBoom = errors.New("boom")

func TestPairingThatSucceedsDoesNotExit(t *testing.T) {
	s, _, _ := newTestServer(t)
	r, d := newDaemonExitRig(t, time.Second)
	paired := make(chan struct{}, 1)
	got := make(chan struct{})
	wireExits(s, d, make(chan os.Signal))
	d.watchPairing(paired, make(chan time.Time), func() { close(got) }, func() {})
	paired <- struct{}{}
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the pairing was never noted")
	}
	if steps := r.record(); len(steps) != 0 {
		t.Fatalf("a good pairing ran %v", steps)
	}
}

// gate holds the inbound worker until the test lets it go.
func gate(d *daemonExit) chan struct{} {
	open := make(chan struct{})
	d.in.put(func() { <-open })
	return open
}

func TestExitFromOutsideRunsTheQueuedItemsFirst(t *testing.T) {
	r, d := newDaemonExitRig(t, 5*time.Second)
	open := gate(d)
	for _, name := range []string{"one", "two", "three"} {
		d.in.put(func() { r.note(name) })
	}
	go d.quit(1, false)
	close(open)
	r.waitExit(t)
	steps := r.record()
	got := strings.Join(steps, ",")
	exit := strings.Index(got, "exit")
	for _, name := range []string{"one", "two", "three"} {
		if at := strings.Index(got, name); at < 0 || at > exit {
			t.Fatalf("steps %s, want %s run before the exit", got, name)
		}
	}
}

func TestExitFromTheWorkerRunsTheItemsBehindItOnTheCaller(t *testing.T) {
	r, d := newDaemonExitRig(t, 5*time.Second)
	open := gate(d)
	d.in.put(func() { d.quit(1, true) })
	d.in.put(func() { r.note("behind-1") })
	d.in.put(func() { r.note("behind-2") })
	close(open)
	r.waitExit(t)
	steps := strings.Join(r.record(), ",")
	if strings.Count(steps, "behind-1") != 1 || strings.Count(steps, "behind-2") != 1 {
		t.Fatalf("steps %s, want each item behind the exit run once", steps)
	}
	if strings.Index(steps, "behind-2") > strings.Index(steps, "exit") {
		t.Fatalf("steps %s, want the items behind the exit run before it", steps)
	}
}

func TestExitWaitsForAPushInFlight(t *testing.T) {
	r, d := newDaemonExitRig(t, 5*time.Second)
	d.posts.Add(1)
	go func() {
		defer d.posts.Done()
		// The push ends only once the exit has started, so the exit must wait for it.
		<-r.intake
		r.note("push")
	}()
	go d.quit(1, false)
	r.waitExit(t)
	steps := strings.Join(r.record(), ",")
	if !strings.Contains(steps, "push") || strings.Index(steps, "push") > strings.Index(steps, "exit") {
		t.Fatalf("steps %s, want the push done before the exit", steps)
	}
}

func TestExitDoesNotWaitPastItsBudget(t *testing.T) {
	cases := map[string]func(d *daemonExit){
		"a worker that hangs": func(d *daemonExit) { d.in.put(func() { select {} }) },
		"a push that hangs":   func(d *daemonExit) { d.posts.Add(1) },
	}
	for name, hang := range cases {
		t.Run(name, func(t *testing.T) {
			r, d := newDaemonExitRig(t, 50*time.Millisecond)
			hang(d)
			start := time.Now()
			go d.quit(1, false)
			r.waitExit(t)
			if took := time.Since(start); took > 2*time.Second {
				t.Fatalf("exit took %s, want it inside the budget", took)
			}
			if !cleanedUp(r.record()) {
				t.Fatalf("steps %v, want the cleanup even after a hang", r.record())
			}
		})
	}
}

func TestInboundDropsEventsOnceTheExitStarted(t *testing.T) {
	r, d := newDaemonExitRig(t, time.Second)
	d.stop(false)
	done := make(chan struct{})
	go func() {
		// A full channel would block a put that did not look at the flag.
		for range inboundDepth + 1 {
			d.in.put(func() { r.note("late") })
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("put blocked after the exit started")
	}
	if n := len(d.in.ch); n != 0 {
		t.Fatalf("%d late events were queued", n)
	}
}

func TestQuitWaitCoversTheExitBudget(t *testing.T) {
	if upkeep.DaemonQuitWait <= exitBudget {
		t.Fatalf("daemonQuitWait %s, want more than the exit budget %s, so a full stop reads as stopped", upkeep.DaemonQuitWait, exitBudget)
	}
}

// Every exit of the daemon goes through daemonExit, so only main itself may call os.Exit.
func TestOnlyMainCallsOsExit(t *testing.T) {
	fset := token.NewFileSet()
	for _, file := range goFiles(t) {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, meowFile(file), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || (fn.Name.Name == "main" && fn.Recv == nil) {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Exit" {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "os" {
						t.Errorf("%s: %s calls os.Exit; route it through daemonExit", fset.Position(call.Pos()), fn.Name.Name)
					}
				}
				return true
			})
		}
	}
}

// A quit that closed the listener owns the exit code, so the serve return waits for it.
func TestServeReturnWaitsForAQuitThatOwnsTheExit(t *testing.T) {
	r, d := newDaemonExitRig(t, time.Second)
	go d.quit(1, false)
	<-r.intake
	returned := make(chan error, 1)
	go func() { returned <- d.afterServe(nil) }()
	if code := r.waitExit(t); code != 1 {
		t.Fatalf("exit code %d, want 1", code)
	}
	select {
	case <-returned:
		t.Fatal("the serve return came back while a quit owned the exit")
	case <-time.After(100 * time.Millisecond):
	}
}
