package cloud115

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseHelpers(t *testing.T) {
	if uid := ExtractUID("CID=abc; UID=309946619_I1_1784298384; SEID=xyz"); uid != "309946619" {
		t.Fatalf("ExtractUID got %q", uid)
	}
	if h := ExtractInfoHash("magnet:?xt=urn:btih:2770FE270845674966E184BE60ED1BE0FE494F3A&dn=Dune"); h != "2770fe270845674966e184be60ed1be0fe494f3a" {
		t.Fatalf("ExtractInfoHash got %q", h)
	}
	code, pwd, ok := ParseShareURL("https://115cdn.com/s/swzyiit3wrb?password=6969", "")
	if !ok || code != "swzyiit3wrb" || pwd != "6969" {
		t.Fatalf("ParseShareURL got (%q, %q, %v)", code, pwd, ok)
	}
	code2, pwd2, ok2 := ParseShareURL("https://anxia.com/s/swhmk2n33mz", "p9c5")
	if !ok2 || code2 != "swhmk2n33mz" || pwd2 != "p9c5" {
		t.Fatalf("ParseShareURL fallback got (%q, %q, %v)", code2, pwd2, ok2)
	}
}

func TestOfflineAndShareReceiveFlows(t *testing.T) {
	var gotPathID, gotReceiveFileIDs, gotReceiveCID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/space":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "data": 33741108675658, "size": "30.69TB", "sign": "SIG123", "time": 1798000000,
			})
		case "/add":
			_ = r.ParseForm()
			gotPathID = r.FormValue("wp_path_id")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "info_hash": "2770fe270845674966e184be60ed1be0fe494f3a", "name": "Dune.Part.Two.2024",
			})
		case "/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"tasks": []map[string]any{
					{"info_hash": "2770fe270845674966e184be60ed1be0fe494f3a", "name": "Dune.Part.Two.2024", "percentDone": 100, "status": 2},
				},
			})
		case "/snap":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"shareinfo": map[string]any{"share_title": "沙丘2 4K"},
					"list": []map[string]any{
						{"cid": "999001", "n": "沙丘2 (2024)"},
						{"fid": "888002", "n": "extra.srt"},
					},
				},
			})
		case "/receive":
			_ = r.ParseForm()
			gotReceiveFileIDs = r.FormValue("file_id")
			gotReceiveCID = r.FormValue("cid")
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		}
	}))
	defer srv.Close()

	c, err := New("UID=309946619_I1_123; CID=x; SEID=y", "")
	if err != nil {
		t.Fatal(err)
	}
	c.hc = srv.Client()
	c.spaceURL = srv.URL + "/space"
	c.addURL = srv.URL + "/add"
	c.listURL = srv.URL + "/list"
	c.snapURL = srv.URL + "/snap"
	c.receiveURL = srv.URL + "/receive"

	res, err := c.AddOfflineURL(context.Background(), "magnet:?xt=urn:btih:2770FE270845674966E184BE60ED1BE0FE494F3A", "3053066738979092431")
	if err != nil || gotPathID != "3053066738979092431" || res.InfoHash != "2770fe270845674966e184be60ed1be0fe494f3a" {
		t.Fatalf("AddOfflineURL failed: res=%+v err=%v path=%q", res, err, gotPathID)
	}

	tasks, err := c.ListOfflineTasks(context.Background())
	if err != nil || len(tasks) != 1 || tasks[0].Status != 2 || tasks[0].PercentDone != 100 {
		t.Fatalf("ListOfflineTasks failed: tasks=%+v err=%v", tasks, err)
	}

	saveRes, err := c.ReceiveShareLink(context.Background(), "https://115.com/s/swzjt593ztd?password=u796", "", "3053066738979092431")
	if err != nil || gotReceiveFileIDs != "999001,888002" || gotReceiveCID != "3053066738979092431" || saveRes.ItemCount != 2 {
		t.Fatalf("ReceiveShareLink failed: res=%+v err=%v fids=%q cid=%q", saveRes, err, gotReceiveFileIDs, gotReceiveCID)
	}
}
