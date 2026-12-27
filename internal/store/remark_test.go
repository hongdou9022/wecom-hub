package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestH5RemarkLifecycle(t *testing.T) {
	st := openTest(t)
	if err := st.SyncH5Users([]User{{UserID: "a", Name: "甲"}, {UserID: "b", Name: "乙"}}, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if st.SetH5Remark("missing", "x") {
		t.Fatal("missing user should not update")
	}
	if !st.SetH5Remark("b", " 小王 ") {
		t.Fatal("set remark")
	}
	u := st.GetH5User("b")
	if u == nil || u.Name != "乙" || u.RemarkName != "小王" || u.DisplayName() != "小王" {
		t.Fatalf("u=%+v", u)
	}
	if names := st.H5DisplayNames(); names["b"] != "小王" || names["a"] != "甲" {
		t.Fatalf("names=%v", names)
	}
	// 通讯录同步更新原微信名时不能清空备注名
	if err := st.SyncH5Users([]User{{UserID: "a", Name: "甲"}, {UserID: "b", Name: "乙改名"}}, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	u = st.GetH5User("b")
	if u == nil || u.Name != "乙改名" || u.RemarkName != "小王" || u.DisplayName() != "小王" {
		t.Fatalf("after sync u=%+v", u)
	}
	users := st.AttachH5Remarks([]User{{UserID: "a", Name: "甲"}, {UserID: "b"}, {UserID: "c", Name: "丙"}})
	if users[0].DisplayName() != "甲" || users[1].DisplayName() != "小王" || users[1].Name != "乙改名" || users[2].DisplayName() != "丙" {
		t.Fatalf("attached=%+v", users)
	}
	if !st.SetH5Remark("b", "") {
		t.Fatal("clear remark")
	}
	u = st.GetH5User("b")
	if u == nil || u.RemarkName != "" || u.DisplayName() != "乙改名" {
		t.Fatalf("cleared u=%+v", u)
	}
}

func TestH5RemarkMigrationOnLegacyTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE h5_users (
		userid TEXT PRIMARY KEY,
		name TEXT NOT NULL DEFAULT '',
		pin_hash TEXT,
		pin_salt TEXT,
		is_admin INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO h5_users (userid, name, updated_at) VALUES ('a', '甲', 1)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	u := reopened.GetH5User("a")
	if u == nil || u.Name != "甲" || u.RemarkName != "" {
		t.Fatalf("legacy migrated u=%+v", u)
	}
	if !reopened.SetH5Remark("a", "老甲") {
		t.Fatal("set remark after migration")
	}
	if got := reopened.GetH5User("a").DisplayName(); got != "老甲" {
		t.Fatalf("display=%q", got)
	}
}
