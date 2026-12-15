package modules

import (
	"slices"
	"testing"

	"github.com/FoxDenHome/core/dashboard/internal/rack"
)

func TestSpread(t *testing.T) {
	for _, c := range []struct {
		n, k int
		want []int
	}{
		{4, 3, []int{1, 2, 1}},
		{0, 3, []int{0, 0, 0}},
		{5, 4, []int{1, 2, 1, 1}},
		{6, 4, []int{1, 2, 2, 1}},
		{3, 0, nil},
	} {
		if got := spread(c.n, c.k); !slices.Equal(got, c.want) {
			t.Errorf("spread(%d, %d) = %v, want %v", c.n, c.k, got, c.want)
		}
	}
}

func slotIDs(g rack.Group) []string {
	var ids []string
	for _, s := range g.Slots {
		if s.Gap {
			ids = append(ids, "-")
		} else {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

func TestPDUProLayout(t *testing.T) {
	p := &unifiPDU{opts: unifiPDUOptions{Outlets: 20, Rows: 2, USB: 4, Wide: 4}}
	groups := p.skeletonOutlets(20)
	if len(groups) != 2 {
		t.Fatalf("%d groups", len(groups))
	}
	usb, ac := groups[0], groups[1]
	if usb.Rows != 2 || usb.Flow != "column" || !slices.Equal(slotIDs(usb), []string{"1", "2", "3", "4"}) {
		t.Errorf("usb = %+v", usb)
	}
	want := []string{"5", "6", "7", "8", "9", "10", "11", "12", "13", "14", "15", "16", "17", "-", "18", "-", "-", "19", "-", "20"}
	if ac.Columns != 12 || !slices.Equal(slotIDs(ac), want) {
		t.Errorf("outlets columns %d = %v", ac.Columns, slotIDs(ac))
	}
	// The bottom row fills exactly the 12 columns.
	cells := 0
	for _, s := range ac.Slots[12:] {
		cells += max(s.Wide, 1)
	}
	if cells != 12 {
		t.Errorf("bottom row is %d columns", cells)
	}
}

func TestOutletName(t *testing.T) {
	p := &unifiPDU{powered: map[string][]string{"7": {"islandfox"}, "11": {"a", "b"}}}
	for _, c := range []struct {
		o    unifiOutlet
		want string
	}{
		{unifiOutlet{Index: 7, Name: "e6:21:02:00:00:01"}, "islandfox"},
		{unifiOutlet{Index: 8, Name: "00:0e:11:14:70:8b"}, "00:0e:11:14:70:8b"},
		{unifiOutlet{Index: 11, Name: "Outlet 11"}, "a, b"},
		{unifiOutlet{Index: 12}, "Outlet 12"},
		{unifiOutlet{Index: 7, Name: "bengalfox A"}, "bengalfox A"},
	} {
		if got := p.outletName(c.o); got != c.want {
			t.Errorf("outletName(%+v) = %q, want %q", c.o, got, c.want)
		}
	}
}
