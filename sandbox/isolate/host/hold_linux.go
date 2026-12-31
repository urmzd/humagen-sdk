package host

import "context"

// hold keeps a second command out of the directories until the first one's
// leftovers are dealt with. Each compares what it finds afterwards with what
// was there before it, so two at once would take each other's for the
// person's own, and put back what the other set aside.
func (i *instance) hold(ctx context.Context, dirs []string) (func(), error) {
	return commandDirs.acquire(ctx, i.done, dirs)
}
