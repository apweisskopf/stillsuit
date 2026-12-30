package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestLoadEgress(t *testing.T) {
	c, err := loadString(t, `{"egress":["Git.Example.com","db.example.com:5432","LOCALHOST:3128","127.1.2.3:8080","10.1.2.3"]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []EgressEntry{
		{Host: "git.example.com"},
		{Host: "db.example.com", Port: 5432},
		{Host: "localhost", Port: 3128, Loopback: true},
		{Host: "127.1.2.3", Port: 8080, Loopback: true},
		{Host: "10.1.2.3"},
	}
	if !reflect.DeepEqual(c.Egress, want) || c.EgressOpen {
		t.Errorf("got %+v, open %v", c.Egress, c.EgressOpen)
	}
	// Only ["*"] opens egress. No key and an empty list block everything.
	for body, open := range map[string]bool{`{}`: false, `{"egress":[]}`: false, `{"egress":["*"]}`: true} {
		if c, err := loadString(t, body); err != nil || len(c.Egress) != 0 || c.EgressOpen != open {
			t.Errorf("%s: got %+v, open %v, %v", body, c.Egress, c.EgressOpen, err)
		}
	}
}

// Only a plain false turns automatic egress off. A null is an error, it must
// not open hosts in silence.
func TestLoadAutoEgress(t *testing.T) {
	for body, want := range map[string]bool{`{}`: true, `{"auto_egress":true}`: true, `{"auto_egress":false}`: false} {
		if c, err := loadString(t, body); err != nil || c.AutoEgress != want {
			t.Errorf("%s: got %v, %v", body, c.AutoEgress, err)
		}
	}
	for _, v := range []string{`null`, `"false"`} {
		if _, err := loadString(t, `{"auto_egress":`+v+`}`); err == nil || !strings.HasSuffix(err.Error(), "config.json: auto_egress must be true or false") {
			t.Errorf("%s: %v", v, err)
		}
	}
	if c, err := Load(t.TempDir()+"/none.json", false); err != nil || !c.AutoEgress {
		t.Errorf("missing file: %v, %v", c.AutoEgress, err)
	}
}

func TestLoadEgressRejects(t *testing.T) {
	for name, tc := range map[string]struct{ body, msg string }{
		"null":       {`{"egress":null}`, "list of strings"},
		"not a list": {`{"egress":"github.com"}`, "list of strings"},
		"number":     {`{"egress":[1]}`, "list of strings"},
		"dup case":   {`{"egress":["a.example.com:22","A.example.com:22"]}`, `"a.example.com:22" and "A.example.com:22"`},
		"dup loop":   {`{"egress":["localhost:3128","127.0.0.2:3128"]}`, `"localhost:3128" and "127.0.0.2:3128"`},
		"open twice": {`{"egress":["*","*"]}`, "single entry"},
	} {
		_, err := loadString(t, tc.body)
		if err == nil || !strings.Contains(err.Error(), "config.json") || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: err = %v, want error naming the file and %q", name, err, tc.msg)
		}
	}
	// Every bad entry form gets the one bad entry error that names it.
	for _, entry := range []string{
		"*", "*:*", "*:443", "*.example.com", "git.*", "10.0.0.0/8", "::1", "[::1]:443", "udp/dns.example.com",
		"https://git.example.com", "localhost", "127.0.0.1", "169.254.169.254", "0.0.0.0",
		"224.0.0.1", "git.example.com:0", "git.example.com:", "", "1.2.3",
	} {
		_, err := loadString(t, `{"egress":["a.example.com","`+entry+`"]}`)
		if err == nil || !strings.Contains(err.Error(), "config.json: egress entry \""+entry+"\": ") {
			t.Errorf("%q: got %v", entry, err)
		}
	}
}
