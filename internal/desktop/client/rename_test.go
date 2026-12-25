package client

import (
	"bytes"
	"testing"
)

func TestRenameIsBoundToRoomAndReconnect(t *testing.T) {
	db := fixture(t)
	origin, _ := serve(t, db, "")
	ctx := t.Context()
	c, _, err := Create(ctx, origin, "甲", "讨论组")
	if err != nil {
		t.Fatal(err)
	}
	old := c.Identity()
	_, _, err = Join(ctx, origin, old.RoomID, "乙", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Call(ctx, "rename", encode(map[string]string{"name": "乙"}))
	checkCode(t, err, "taken")
	if c.Identity() != old {
		t.Fatal("failed rename changed identity")
	}
	call(t, c, "rename", map[string]string{"name": "  新甲  "})
	next := c.Identity()
	old.Name = "新甲"
	if old != next {
		t.Fatal("identity changed")
	}
	_, snapshot, err := Join(ctx, origin, next.RoomID, next.Name, &next)
	if err != nil || !bytes.Contains(snapshot, []byte("新甲")) {
		t.Fatal("rejoin", err)
	}
}
