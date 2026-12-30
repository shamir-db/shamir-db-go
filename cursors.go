package shamir

import "container/list"

// maxCursors bounds the cursors that nobody reads to their end or cancels. The server ends
// one that was not used for a minute.
const maxCursors = 1 << 12

// cursors are the requests that have opened the cursors of the session: only they know the
// names of the rows. When there are too many, the one goes that was not used for longest.
type cursors struct {
	byID map[uint64]*list.Element
	// order begins with the one that was not used for longest.
	order list.List
}

type cursor struct {
	id     uint64
	opened *sent
}

// get gives the request that has opened a cursor, or nil.
func (c *cursors) get(id uint64) *sent {
	at := c.byID[id]
	if at == nil {
		return nil
	}
	c.order.MoveToBack(at)
	return at.Value.(cursor).opened
}

func (c *cursors) keep(id uint64, opened *sent) {
	c.drop(id)
	if c.byID == nil {
		c.byID = map[uint64]*list.Element{}
	}
	if len(c.byID) >= maxCursors {
		c.drop(c.order.Front().Value.(cursor).id)
	}
	c.byID[id] = c.order.PushBack(cursor{id, opened})
}

func (c *cursors) drop(id uint64) {
	if at := c.byID[id]; at != nil {
		c.order.Remove(at)
		delete(c.byID, id)
	}
}

func (c *cursors) clear() {
	c.order.Init()
	clear(c.byID)
}
