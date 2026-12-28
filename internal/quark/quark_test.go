package quark

import "testing"

func TestParseShareLink(t *testing.T) {
	id, pwd, ok := ParseShareLink("https://pan.quark.cn/s/798a0e578843?pwd=ab12", "")
	if !ok || id != "798a0e578843" || pwd != "ab12" {
		t.Fatalf("unexpected parse: ok=%v id=%q pwd=%q", ok, id, pwd)
	}
	id2, pwd2, ok2 := ParseShareLink("https://pan.quark.cn/s/37f5aeb7ebfe", "9988")
	if !ok2 || id2 != "37f5aeb7ebfe" || pwd2 != "9988" {
		t.Fatalf("unexpected fallback pwd: ok=%v id=%q pwd=%q", ok2, id2, pwd2)
	}
	if IsShareLink("https://115.com/s/swf2en533xj") {
		t.Fatalf("115 link should not match quark share")
	}
}

func TestExtractQRDataURL(t *testing.T) {
	st := "need verify:\n<body><img src=\"data:image/jpeg;base64,abc123+/==\"/></body>"
	got := extractQRDataURL(st)
	if got != "data:image/jpeg;base64,abc123+/==" {
		t.Fatalf("got %q", got)
	}
}
