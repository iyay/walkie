package harnesskit

import (
	"errors"
	"testing"
)

// useFakeLease makes the lease check read this answer instead of running omp.
func useFakeLease(t *testing.T, out string, err error) {
	t.Helper()
	old := OmpLeaseOutput
	OmpLeaseOutput = func(string) (string, error) { return out, err }
	t.Cleanup(func() { OmpLeaseOutput = old })
}

func TestOMPLease(t *testing.T) {
	const id = "01a19b29-76e8-7023"
	cases := []struct {
		name string
		out  string
		err  error
		want LeaseState
	}{
		{"held", `{"held":["01a19b29-76e8-7023"],"unknown":[]}`, nil, LeaseHeld},
		{"free", `{"held":[],"unknown":[]}`, nil, LeaseFree},
		{"held by another id only", `{"held":["other"],"unknown":[]}`, nil, LeaseFree},
		{"wrapper lines before the JSON", "  Launching OMP\n{\"note\":1\n{\"held\":[\"01a19b29-76e8-7023\"],\"unknown\":[]}\n", nil, LeaseHeld},
		{"wrapper line after the JSON", "{\"held\":[],\"unknown\":[]}\n  bye\n", nil, LeaseFree},
		{"two answers, the last one wins", "{\"held\":[],\"unknown\":[]}\n{\"held\":[\"01a19b29-76e8-7023\"],\"unknown\":[]}\n", nil, LeaseHeld},
		{"a last JSON line without the lists", "{\"held\":[],\"unknown\":[]}\n{\"ok\":true}\n", nil, LeaseUnknown},
		{"id in unknown", `{"held":[],"unknown":["01a19b29-76e8-7023"]}`, nil, LeaseUnknown},
		{"held and unknown", `{"held":["01a19b29-76e8-7023"],"unknown":["01a19b29-76e8-7023"]}`, nil, LeaseUnknown},
		{"omp missing or nonzero exit", `{"held":[],"unknown":[]}`, errors.New("exit status 1"), LeaseUnknown},
		{"no JSON line", "unknown command session\n", nil, LeaseUnknown},
		{"empty output", "", nil, LeaseUnknown},
		{"JSON without the lists", `{"ok":true}`, nil, LeaseUnknown},
		{"JSON that is not an object", `[1,2]`, nil, LeaseUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			useFakeLease(t, c.out, c.err)
			if got := OmpLease(id); got != c.want {
				t.Fatalf("OmpLease = %v, want %v", got, c.want)
			}
		})
	}
}

func TestOMPLeaseEmptyIDIsUnknown(t *testing.T) {
	useFakeLease(t, `{"held":[],"unknown":[]}`, nil)
	if got := OmpLease(""); got != LeaseUnknown {
		t.Fatalf("OmpLease(\"\") = %v, want unknown", got)
	}
}
