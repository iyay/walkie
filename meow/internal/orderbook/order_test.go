package orderbook

import "testing"

func TestOldOpenOrderLineWithNoKindIsAnOrder(t *testing.T) {
	if !(OpenOrder{ID: "O1"}).IsOrder() {
		t.Fatal("an old line has no kind and must read as an order")
	}
}
