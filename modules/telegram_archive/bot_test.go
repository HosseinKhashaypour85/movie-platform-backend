package telegram_archive

import "testing"

func TestParseTitleAndKind(t *testing.T) {
	tests:=[]struct{input,title,kind string}{
		{"فیلم: Inception 2010\nکیفیت 1080p","Inception","movie"},
		{"سریال: Dark 2017 فصل ۱","Dark","series"},
		{"The Bear S02E03 2023","The Bear","series"},
		{"Interstellar 2014","Interstellar","movie"},
	}
	for _,tt:=range tests{
		title,kind:=parseTitleAndKind(tt.input)
		if title!=tt.title||kind!=tt.kind{t.Errorf("parseTitleAndKind(%q)=(%q,%q), want (%q,%q)",tt.input,title,kind,tt.title,tt.kind)}
	}
}

func TestParseAdminIDs(t *testing.T){
	got:=parseAdminIDs("123, nope, -5, 456")
	if len(got)!=2||got[0]!=123||got[1]!=456{t.Fatalf("unexpected admin IDs: %#v",got)}
}
