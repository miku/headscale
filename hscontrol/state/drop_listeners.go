package state

import (
	"fmt"

	hsdb "github.com/juanfont/headscale/hscontrol/db"
	"github.com/juanfont/headscale/hscontrol/types"
	"github.com/rs/zerolog/log"
)

// dropStoredListeners removes, with collect_services off, the listening
// ports that nodes reported while it was on: from the loaded nodes and from
// the database, offline nodes included. Clients stop collecting when told,
// but they don't send their Hostinfo again just for that, so without this
// the ports would stay stored until each node's Hostinfo changes for
// another reason.
func dropStoredListeners(db *hsdb.HSDatabase, nodes types.Nodes) error {
	dropped := 0

	for _, node := range nodes {
		if !types.DropListeners(node.Hostinfo) {
			continue
		}

		err := db.DB.Select("Hostinfo").Updates(node).Error
		if err != nil {
			return fmt.Errorf("dropping the stored services of node %d: %w", node.ID, err)
		}

		dropped++
	}

	if dropped > 0 {
		log.Info().Int("nodes", dropped).Msg("collect_services is off: dropped stored listening ports")
	}

	return nil
}
