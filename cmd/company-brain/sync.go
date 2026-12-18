// sync runs one named connector against a tenant and prints the result.
// Today the only connector is affine; markdown directories go through
// import.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/connector"
	"github.com/lucasfth/company-brain/internal/store"
)

// newConnector builds the named connector from environment. Adding a
// connector means adding a case here.
func newConnector(name string) (connector.Connector, error) {
	switch name {
	case "affine":
		return connector.NewAFFiNE()
	default:
		return nil, fmt.Errorf("unknown connector %q (known: affine)", name)
	}
}

// runSync implements: company-brain sync -connector <name> -tenant <slug>
// [-prefix <folder>]. It records the run in connector_last_sync so the
// scheduled loop in serve knows when the tenant is due again.
func runSync(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	name := fs.String("connector", "", "connector name: affine (required)")
	tenant := fs.String("tenant", "", "company slug (required)")
	prefixFlag := fs.String("prefix", "", "target folder prefix; default from the connector")
	fs.Parse(args)
	if *name == "" || *tenant == "" {
		fmt.Fprintln(fs.Output(), "usage: company-brain sync -connector <name> -tenant <slug> [-prefix <folder>]")
		return fmt.Errorf("sync needs -connector and -tenant")
	}
	c, err := newConnector(*name)
	if err != nil {
		return err
	}
	prefix := *prefixFlag
	if prefix == "" {
		// Only affine exists today; its default prefix lives in the package.
		prefix = connector.AFFINE_PREFIX
	}
	if prefix != "" {
		if prefix, err = acl.CleanFolderPath(prefix); err != nil {
			return fmt.Errorf("prefix %q: %w", prefix, err)
		}
	}

	st, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer st.Close()

	id, err := tenantID(ctx, st, *tenant)
	if err != nil {
		return err
	}
	out, err := c.Sync(ctx, st, id, prefix)
	if err != nil {
		return err
	}
	syncedAt, err := time.Parse(time.RFC3339, out.SyncedAt)
	if err != nil {
		syncedAt = time.Now().UTC()
	}
	if err := st.RecordConnectorSync(ctx, &store.Identity{TenantID: id, Name: "cli"}, c.Name(), syncedAt,
		map[string]any{"created": len(out.Created), "updated": len(out.Updated), "unchanged": len(out.Unchanged),
			"removed_at_source": len(out.Removed), "skipped": len(out.Skipped)}); err != nil {
		return err
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
	fmt.Fprintf(os.Stderr, "%s: tenant=%s created=%d updated=%d unchanged=%d removed=%d skipped=%d\n",
		c.Name(), *tenant, len(out.Created), len(out.Updated), len(out.Unchanged), len(out.Removed), len(out.Skipped))
	return nil
}
