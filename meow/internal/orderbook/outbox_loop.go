package orderbook

// Recorded are the orders a queued answer named when it was queued and that are still
// open. An order that came in while the answer waited is not what it answers, so it stays open.
func (b *OrderBook) Recorded(dir string, n int, ids []string) []OpenOrder {
	if n == 0 || len(ids) == 0 {
		return nil
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []OpenOrder
	for _, o := range b.Open(dir, n) {
		if want[o.ID] {
			out = append(out, o)
		}
	}
	return out
}
