package dispatch

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"text/tabwriter"

	"github.com/KudcraftsHQ/meta-ads-cli/internal/config"
	"github.com/KudcraftsHQ/meta-ads-cli/internal/graph"
	"github.com/spf13/cobra"
)

// ConfigCommand inspects credentials. It never prints a token: the useful
// question is "which account am I about to act on", and that can be answered
// without putting a secret on screen or in a shell history file.
func ConfigCommand(rt *Runtime) *cobra.Command {
	cmd := &cobra.Command{
		Use:          "config",
		Short:        "Inspect profiles and credentials",
		GroupID:      "discovery",
		SilenceUsage: true,
	}

	show := &cobra.Command{
		Use:          "show",
		Short:        "Show the resolved settings for this invocation",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c := rt.Config
			view := map[string]any{
				"profile":      c.Profile,
				"label":        c.Label,
				"config_file":  config.Path(),
				"account_id":   c.AccountID,
				"api_version":  c.APIVersion,
				"access_token": describeSecret(c.AccessToken),
				"app_secret":   describeSecret(c.AppSecret),
			}
			if rt.isStructured() {
				return rt.RenderValue(view)
			}
			tw := tabwriter.NewWriter(rt.Out, 0, 0, 2, ' ', 0)
			for _, k := range []string{"profile", "label", "config_file", "account_id", "api_version", "access_token", "app_secret"} {
				if k == "label" && c.Label == "" {
					continue
				}
				fmt.Fprintf(tw, "%s\t%v\n", k, view[k])
			}
			return tw.Flush()
		},
	}

	profiles := &cobra.Command{
		Use:          "profiles",
		Short:        "List the profiles defined in the config file",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			file, err := config.Load()
			if err != nil {
				return err
			}
			names := file.Names()
			if rt.isStructured() {
				rows := make([]map[string]any, 0, len(names))
				for _, n := range names {
					p := file.Profiles[n]
					rows = append(rows, map[string]any{
						"name":       n,
						"label":      p.Label,
						"account_id": config.NormalizeAccountID(p.AccountID),
					})
				}
				return rt.RenderValue(rows)
			}
			if len(names) == 0 {
				fmt.Fprintf(rt.Out, "no profiles defined in %s\n", file.Path)
				return nil
			}
			width := 0
			for _, n := range names {
				width = max(width, len(n))
			}
			for _, n := range names {
				line := fmt.Sprintf("%-*s  %s", width, n, file.Profiles[n].Label)
				fmt.Fprintln(rt.Out, strings.TrimRight(line, " "))
			}
			return nil
		},
	}

	verify := &cobra.Command{
		Use:   "verify",
		Short: "Check the credentials against the API",
		Long:  "Calls /me and, when an account is configured, reads it back -- the fastest way to tell a bad token from a bad account id.",
		Args:  cobra.NoArgs,

		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := rt.Config.RequireToken(); err != nil {
				return err
			}
			result := map[string]any{"profile": rt.Config.Profile}

			raw, err := rt.Client.Do(cmd.Context(), graph.Request{
				Method: http.MethodGet, Path: "me",
				Params: map[string]any{"fields": "id,name"},
			})
			if err != nil {
				return err
			}
			result["me"] = rawValue(raw)

			if rt.Config.AccountID != "" {
				raw, err := rt.Client.Do(cmd.Context(), graph.Request{
					Method: http.MethodGet,
					Path:   config.NormalizeAccountID(rt.Config.AccountID),
					Params: map[string]any{"fields": "id,name,account_status,currency,timezone_name"},
				})
				if err != nil {
					return fmt.Errorf("token is valid but the account is not readable: %w", err)
				}
				result["account"] = rawValue(raw)
			}
			return rt.RenderValue(result)
		},
	}

	accounts := &cobra.Command{
		Use:   "accounts",
		Short: "List the ad accounts the token can see, and which profile names each",
		Long: "Reads me/adaccounts with the resolved token and matches the result against\n" +
			"the profiles in the config file. `default` marks the account this invocation\n" +
			"would act on.",
		Example:      "  meta-ads config accounts -o table\n  meta-ads config accounts --profile client-b",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if rt.Client.DryRun {
				raw, err := rt.Client.Do(cmd.Context(), adAccountsRequest())
				if err != nil {
					return err
				}
				return rt.Render(raw)
			}
			if err := rt.Config.RequireToken(); err != nil {
				return err
			}
			rows, err := listAdAccounts(cmd.Context(), rt.Client)
			if err != nil {
				return err
			}

			visible := map[string]bool{}
			for _, row := range rows {
				id, _ := row["id"].(string)
				visible[id] = true
				var names, labels []string
				for _, p := range rt.multi.file.ForAccount(id) {
					names = append(names, p.Name)
					if p.Label != "" {
						labels = append(labels, p.Label)
					}
				}
				row["profile"] = strings.Join(names, ",")
				row["label"] = strings.Join(labels, ",")
				row["default"] = id == rt.Config.AccountID
			}
			for _, p := range rt.multi.file.WithAccounts() {
				if id := config.NormalizeAccountID(p.AccountID); !visible[id] {
					rt.Warnf("profile %s (%s) is not visible to this token", p.Name, id)
				}
			}
			if len(rt.Columns) == 0 {
				rt.Columns = []string{"id", "name", "account_status", "currency", "timezone_name", "profile", "label", "default"}
			}
			data := make([]any, len(rows))
			for i, row := range rows {
				data[i] = row
			}
			return rt.RenderValue(map[string]any{"data": data})
		},
	}

	cmd.AddCommand(show, profiles, accounts, verify)
	return cmd
}

func describeSecret(v string) string {
	if v == "" {
		return "(not set)"
	}
	return fmt.Sprintf("set (%d chars)", len(v))
}

func rawValue(raw []byte) any {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	return v
}
