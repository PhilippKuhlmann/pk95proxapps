package laravel

import (
	"reflect"
	"testing"
)

func TestPHPValues(t *testing.T) {
	written := `O:22:"App\Jobs\SendCoreEvent":1:{s:5:"event";a:4:{s:4:"body";N;s:4:"data";a:2:{s:12:"deploymentId";i:1;s:5:"proxy";b:1;}s:5:"title";s:15:"Grüße „x“";s:4:"type";s:1:"y";}}`
	want := Object{`App\Jobs\SendCoreEvent`, []Prop{{"event", map[string]any{
		"body": nil, "type": "y", "title": "Grüße „x“", "data": map[string]any{"deploymentId": int64(1), "proxy": true}}}}}
	got, err := Unserialize(written)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%#v, %v", got, err)
	}
	if again, err := Serialize(want); err != nil || again != written {
		t.Fatalf("%s\n%s, %v", again, written, err)
	}
	if v, err := Unserialize(`a:2:{i:0;d:1.5;i:1;i:-3;}`); err != nil || !reflect.DeepEqual(v, map[string]any{"0": 1.5, "1": int64(-3)}) {
		t.Fatalf("%v, %v", v, err)
	}
	for _, broken := range []string{"", "N", "x:1;", "i:a;", `s:99:"a";`, `s:1:"ab";`, "a:1:{i:0;", `a:9999999999:{`, "N;N;", "i:1", `O:1:"A":1:{i:1;i:2;`} {
		if _, err := Unserialize(broken); err == nil {
			t.Errorf("%q angenommen", broken)
		}
	}
	if _, err := Serialize(struct{}{}); err == nil {
		t.Error("unbekannter Typ angenommen")
	}
}
