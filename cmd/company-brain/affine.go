// affine syncs a self-hosted AFFiNE workspace into the brain. Documents and
// members come from the workspace's GraphQL API; re-running is idempotent.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/connector"
)

func runAffine(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("affine", flag.ExitOnError)
	tenant := fs.String("tenant", "", "company slug (required)")
	prefixFlag := fs.String("prefix", "", "target folder prefix (default company/affine/)")
	fs.Parse(args)
	if *tenant == "" {
		fmt.Fprintln(fs.Output(), "usage: company-brain affine -tenant <slug> [-prefix company/affine]")
		return fmt.Errorf("affine needs -tenant")
	}
	prefix := *prefixFlag
	if prefix == "" {
		prefix = connector.AFFINE_PREFIX
	}
	prefix, err := acl.CleanFolderPath(prefix)
	if err != nil {
		return fmt.Errorf("prefix %q: %w", prefix, err)
	}

	a, err := connector.NewAFFiNE()
	if err != nil {
		return err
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

	out, err := a.Sync(ctx, st, id, prefix)
	if err != nil {
		return err
	}
	fmt.Printf("affine: tenant=%s workspace=%s prefix=%s\n", *tenant, os.Getenv("AFFINE_WORKSPACE_ID"), prefix)
	fmt.Printf("  created   %d\n  updated   %d\n  unchanged %d\n  removed   %d\n  skipped   %d\n",
		len(out.Created), len(out.Updated), len(out.Unchanged), len(out.Removed), len(out.Skipped))
	return nil
}
