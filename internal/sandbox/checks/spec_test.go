package checks

import "testing"

func TestParseSpec(t *testing.T) {
	cs, err := ParseSpec([]byte(`{"checks":[{"fileExists":{"path":"/root/a"}},{"script":{"source":"true","timeoutMs":1000}}]}`))
	if err != nil || len(cs) != 2 {
		t.Fatalf("%v, %v", cs, err)
	}
	for _, bad := range []string{
		``, `{}`, `[]`, `{"checks":[]}`, `{"checks":[{}]}`, `{"type":"command","run":"true"}`,
		`{"sessionId":"x","checks":[{"userExists":{"name":"a"}}]}`,
		`{"checks":[{"fileExists":{"path":"~/a"}}]}`,
		`{"checks":[{"fileContains":{"path":"/a"}}]}`,
		`{"checks":[{"portListening":{"port":70000}}]}`,
		`{"checks":[{"script":{"source":" "}}]}`,
	} {
		if _, err := ParseSpec([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
