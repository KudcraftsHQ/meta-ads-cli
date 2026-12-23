// Package config resolves credentials and defaults.
//
// Precedence, highest first: explicit flags, then environment variables, then
// the selected profile in the config file, then the file's [default] profile,
// then the built-in default. Env-only auth works fine for one ad account;
// profiles exist because most people end up juggling several.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Config is the resolved settings for one invocation.
type Config struct {
	AccessToken string
	AppSecret   string
	AccountID   string
	APIVersion  string
	Profile     string
	// Label is the human name of the profile that owns AccountID, if any.
	Label string
}

// Profile is one named section of the config file.
type Profile struct {
	Name        string
	Label       string
	AccessToken string
	AppSecret   string
	AccountID   string
	APIVersion  string

	// noAppSecret records an explicit `app_secret = ""`, which stops the
	// profile inheriting [default]'s. A token from another app needs that:
	// signing it with the wrong secret makes Meta reject every call.
	noAppSecret bool
}

// File is a parsed config file.
type File struct {
	Path     string
	Profiles map[string]Profile
}

const (
	envToken      = "META_ACCESS_TOKEN"
	envSecret     = "META_APP_SECRET"
	envAccount    = "META_ACCOUNT_ID"
	envAPIVersion = "META_API_VERSION"
	envProfile    = "META_PROFILE"
	envConfigPath = "META_ADS_CONFIG"

	defaultProfile = "default"
)

// Path returns the config file location, honouring META_ADS_CONFIG and
// XDG_CONFIG_HOME.
func Path() string {
	if p := os.Getenv(envConfigPath); p != "" {
		return p
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "meta-ads.toml"
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "meta-ads", "config.toml")
}

// Load reads and parses the config file. A missing file is not an error --
// environment-only usage is fully supported.
func Load() (*File, error) {
	path := Path()
	f := &File{Path: path, Profiles: map[string]Profile{}}

	fh, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return f, nil
		}
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer fh.Close()

	current := defaultProfile
	scanner := bufio.NewScanner(fh)
	line := 0
	for scanner.Scan() {
		line++
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
			current = strings.TrimSpace(text[1 : len(text)-1])
			if current == "" {
				return nil, fmt.Errorf("%s:%d: empty profile name", path, line)
			}
			continue
		}
		key, value, ok := strings.Cut(text, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected key = value", path, line)
		}
		key = strings.TrimSpace(key)
		value = unquote(strings.TrimSpace(value))

		p := f.Profiles[current]
		p.Name = current
		switch key {
		case "access_token":
			p.AccessToken = value
		case "app_secret":
			p.AppSecret = value
			p.noAppSecret = value == ""
		case "account_id":
			p.AccountID = value
		case "api_version":
			p.APIVersion = value
		case "label":
			p.Label = value
		default:
			return nil, fmt.Errorf("%s:%d: unknown key %q", path, line, key)
		}
		f.Profiles[current] = p
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return f, nil
}

func unquote(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// Names lists the profiles defined in the file, sorted.
func (f *File) Names() []string {
	out := make([]string, 0, len(f.Profiles))
	for name := range f.Profiles {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// WithAccounts lists the profiles that name an ad account, [default] first and
// the rest sorted.
func (f *File) WithAccounts() []Profile {
	var out []Profile
	if p := f.Profiles[defaultProfile]; p.AccountID != "" {
		out = append(out, p)
	}
	for _, name := range f.Names() {
		if p := f.Profiles[name]; name != defaultProfile && p.AccountID != "" {
			out = append(out, p)
		}
	}
	return out
}

// ForAccount lists the profiles that point at one ad account.
func (f *File) ForAccount(id string) []Profile {
	var out []Profile
	for _, p := range f.WithAccounts() {
		if NormalizeAccountID(p.AccountID) == NormalizeAccountID(id) {
			out = append(out, p)
		}
	}
	return out
}

// Overrides are the values supplied on the command line.
type Overrides struct {
	Profile     string
	AccessToken string
	AppSecret   string
	// AccountID is an account id, with or without act_, or a profile name.
	AccountID  string
	APIVersion string
}

// Resolve merges flags, environment and file into the settings to use.
// defaultAPIVersion is the version the embedded tree was generated against; it
// applies only when nothing else specifies one.
func Resolve(o Overrides, defaultAPIVersion string) (Config, error) {
	file, err := Load()
	if err != nil {
		return Config{}, err
	}
	return file.Resolve(o, defaultAPIVersion)
}

// Resolve is the package-level Resolve against an already loaded file. Every
// error it returns is about a value the caller supplied.
func (f *File) Resolve(o Overrides, defaultAPIVersion string) (Config, error) {
	name := firstNonEmpty(o.Profile, os.Getenv(envProfile), defaultProfile)

	accountID := o.AccountID
	if accountID != "" {
		if named, ok := f.Profiles[accountID]; ok {
			if named.AccountID == "" {
				return Config{}, fmt.Errorf("profile %q in %s has no account_id", named.Name, f.Path)
			}
			accountID = named.AccountID
			// Naming a profile as the account means its credentials too,
			// unless --profile said whose to use.
			if o.Profile == "" {
				name = named.Name
			}
		} else if !isAccountID(accountID) {
			msg := fmt.Sprintf("%q is neither an ad account id (act_<digits>) nor a profile in %s", accountID, f.Path)
			if known := f.Names(); len(known) > 0 {
				msg += fmt.Sprintf(" (have: %s)", strings.Join(known, ", "))
			}
			return Config{}, errors.New(msg)
		}
	}

	p, ok := f.Profiles[name]
	if !ok && o.Profile != "" {
		known := f.Names()
		if len(known) == 0 {
			return Config{}, fmt.Errorf("profile %q requested but %s defines none", name, f.Path)
		}
		return Config{}, fmt.Errorf("profile %q not found in %s (have: %s)",
			name, f.Path, strings.Join(known, ", "))
	}

	// Credentials left out of a named profile come from [default], so several
	// accounts can share one token. The account itself is never inherited: a
	// profile that forgot its account_id must not quietly act on another one.
	// A profile that does not exist inherits nothing, so a typo in META_PROFILE
	// still surfaces as missing credentials.
	if base := f.Profiles[defaultProfile]; ok && name != defaultProfile {
		p.AccessToken = firstNonEmpty(p.AccessToken, base.AccessToken)
		p.APIVersion = firstNonEmpty(p.APIVersion, base.APIVersion)
		if !p.noAppSecret {
			p.AppSecret = firstNonEmpty(p.AppSecret, base.AppSecret)
		}
	}

	cfg := Config{
		Profile:     name,
		AccessToken: firstNonEmpty(o.AccessToken, os.Getenv(envToken), p.AccessToken),
		AppSecret:   firstNonEmpty(o.AppSecret, os.Getenv(envSecret), p.AppSecret),
		AccountID:   firstNonEmpty(accountID, os.Getenv(envAccount), p.AccountID),
		APIVersion:  firstNonEmpty(o.APIVersion, os.Getenv(envAPIVersion), p.APIVersion, defaultAPIVersion),
	}
	if cfg.APIVersion != "" && !strings.HasPrefix(cfg.APIVersion, "v") {
		cfg.APIVersion = "v" + cfg.APIVersion
	}
	if cfg.AccountID == "" || NormalizeAccountID(cfg.AccountID) == NormalizeAccountID(p.AccountID) {
		cfg.Label = p.Label
	} else if owners := f.ForAccount(cfg.AccountID); len(owners) > 0 {
		cfg.Label = owners[0].Label
	}
	return cfg, nil
}

// RequireToken returns an actionable error when no access token was found.
func (c Config) RequireToken() error {
	if c.AccessToken != "" {
		return nil
	}
	return fmt.Errorf("no access token: set %s, or add access_token to a profile in %s",
		envToken, Path())
}

// NormalizeAccountID accepts either "123" or "act_123" and returns the act_
// form the Graph API expects.
func NormalizeAccountID(id string) string {
	if id == "" || strings.HasPrefix(id, "act_") {
		return id
	}
	return "act_" + id
}

// isAccountID reports whether s is "123" or "act_123".
func isAccountID(s string) bool {
	digits := strings.TrimPrefix(s, "act_")
	return digits != "" && strings.Trim(digits, "0123456789") == ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
