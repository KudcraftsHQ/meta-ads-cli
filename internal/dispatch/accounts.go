package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/KudcraftsHQ/meta-ads-cli/internal/config"
	"github.com/KudcraftsHQ/meta-ads-cli/internal/graph"
	"github.com/KudcraftsHQ/meta-ads-cli/internal/output"
	"github.com/spf13/cobra"
)

// Reading several ad accounts in one command.
//
// This is opt-in per command: setup refuses --all-accounts and account lists on
// any command that does not carry the multiAccountOK annotation, so a write, or
// a command added later, can never fan out by accident.

// multiAccountOK marks a command as able to read several ad accounts.
const multiAccountOK = "multi-account"

var errIDWithAccounts = graph.Usagef("an id cannot be combined with --all-accounts or a list of accounts")

// multiAccount is what a command needs to act on more than one ad account.
type multiAccount struct {
	on    bool
	all   bool     // --all-accounts
	names []string // the --account list, ids or profile names

	file      *config.File
	resolve   func(account string) (config.Config, error)
	newClient func(config.Config) *graph.Client
}

// accountNames reads --account / --account-id as a list.
func accountNames(cmd *cobra.Command, g *globals) ([]string, error) {
	if g.account != "" && g.accountID != "" && g.account != g.accountID {
		return nil, graph.Usagef("--account and --account-id are the same flag; pass one of them")
	}
	given := g.account
	if given == "" {
		given = g.accountID
	}

	var names []string
	for _, name := range strings.Split(given, ",") {
		name = strings.TrimSpace(name)
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	// `--account "$UNSET"` must not quietly fall back to the default account.
	if len(names) == 0 && (given != "" || cmd.Root().PersistentFlags().Changed("account")) {
		return nil, graph.Usagef("--account is empty")
	}
	if g.allAccounts && len(names) > 0 {
		return nil, graph.Usagef("--all-accounts cannot be combined with --account")
	}
	return names, nil
}

// accounts resolves the requested accounts, each with its own credentials and
// without duplicates.
//
// In a dry run the list of accounts may itself need a request that must not be
// sent; its description is returned instead.
func (r *Runtime) accounts(ctx context.Context) ([]config.Config, json.RawMessage, error) {
	names := r.multi.names
	if r.multi.all {
		for _, p := range r.multi.file.WithAccounts() {
			names = append(names, p.Name)
		}
	}

	var out []config.Config
	seen := map[string]bool{}
	for _, name := range names {
		cfg, err := r.multi.resolve(name)
		if err != nil {
			return nil, nil, err
		}
		if !seen[cfg.AccountID] {
			seen[cfg.AccountID] = true
			out = append(out, cfg)
		}
	}

	// One configured account is not a list of accounts, so ask Meta.
	if r.multi.all && len(out) < 2 {
		if r.Client.DryRun {
			raw, err := r.Client.Do(ctx, adAccountsRequest())
			return nil, raw, err
		}
		if err := r.Config.RequireToken(); err != nil {
			return nil, nil, err
		}
		rows, err := listAdAccounts(ctx, r.Client)
		if err != nil {
			return nil, nil, fmt.Errorf("list ad accounts: %w", err)
		}
		for _, row := range rows {
			id, _ := row["id"].(string)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			cfg := r.Config
			cfg.AccountID = id
			out = append(out, cfg)
		}
		if len(out) == 0 {
			return nil, nil, fmt.Errorf("this token can see no ad accounts")
		}
	}

	if !r.Client.DryRun {
		for _, cfg := range out {
			if err := cfg.RequireToken(); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", cfg.AccountID, err)
			}
		}
	}
	return out, nil, nil
}

// runAccounts issues the same GET against every requested account and merges
// the rows into one list. ndjson streams them as they arrive.
//
// The first failure stops the run: a merged report that is silently missing an
// account is worse than none, and pressing on through a throttle extends it.
func runAccounts(ctx context.Context, rt *Runtime, endpoint string, params map[string]any, all bool, maxItems int) error {
	accounts, lookup, err := rt.accounts(ctx)
	if err != nil {
		return err
	}
	if lookup != nil {
		rt.Warnf("the accounts to read are only known after this lookup")
		return rt.Render(lookup)
	}

	stream := json.NewEncoder(rt.Out)
	stream.SetEscapeHTML(false)
	rows := []any{}
	summaries := map[string]any{}

	// Accounts sharing credentials share a client, and with it the
	// once-per-client rate-limit warning.
	clients := map[[3]string]*graph.Client{}

	for _, cfg := range accounts {
		account := cfg.AccountID
		key := [3]string{cfg.AccessToken, cfg.AppSecret, cfg.APIVersion}
		client := clients[key]
		if client == nil {
			client = rt.multi.newClient(cfg)
			clients[key] = client
		}

		add := func(page *graph.Page) error {
			if len(page.Summary) > 0 && summaries[account] == nil {
				summaries[account] = rawValue(page.Summary)
			}
			for _, item := range page.Data {
				row := rawValue(item)
				// Most edges do not return the account a row belongs to.
				if obj, ok := row.(map[string]any); ok && !client.DryRun && obj["account_id"] == nil {
					obj["account_id"] = strings.TrimPrefix(account, "act_")
				}
				if rt.Format == output.NDJSON {
					if err := stream.Encode(row); err != nil {
						return err
					}
					continue
				}
				rows = append(rows, row)
			}
			return nil
		}

		req := graph.Request{Method: http.MethodGet, Path: joinPath(account, endpoint), Params: params}
		if all {
			err = client.Walk(ctx, req, maxItems, add)
		} else {
			err = onePage(ctx, rt, client, req, account, add)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", account, err)
		}
	}

	if rt.Format == output.NDJSON {
		return nil
	}
	merged := map[string]any{"data": rows}
	if len(summaries) > 0 {
		merged["summaries"] = summaries
	}
	return rt.RenderValue(merged)
}

// onePage reads a single response, treating a bare object as a one-row page.
func onePage(ctx context.Context, rt *Runtime, client *graph.Client, req graph.Request, account string, add graph.PageFunc) error {
	raw, err := client.Do(ctx, req)
	if err != nil {
		return err
	}
	if !graph.IsList(raw) {
		return add(&graph.Page{Data: []json.RawMessage{raw}})
	}
	var page graph.Page
	if err := json.Unmarshal(raw, &page); err != nil {
		return fmt.Errorf("parse list response: %w", err)
	}
	// The merged result has no cursor to carry, so say so out loud.
	if page.Paging != nil && page.Paging.Next != "" {
		rt.Warnf("%s has more rows than one page; add --all to read them", account)
	}
	return add(&page)
}

func adAccountsRequest() graph.Request {
	return graph.Request{
		Method: http.MethodGet,
		Path:   "me/adaccounts",
		Params: map[string]any{
			"fields": "id,name,account_status,currency,timezone_name",
			"limit":  200,
		},
	}
}

// listAdAccounts reads every ad account the client's token can see.
func listAdAccounts(ctx context.Context, c *graph.Client) ([]map[string]any, error) {
	raw, err := c.WalkAll(ctx, adAccountsRequest(), 0)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse ad accounts: %w", err)
	}
	return doc.Data, nil
}
