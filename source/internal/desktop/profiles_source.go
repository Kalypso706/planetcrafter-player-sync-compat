package desktop

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	nexusModPage        = regexp.MustCompile(`^/planetcrafter/mods/([1-9][0-9]{0,9})$`)
	thunderstoreModPage = regexp.MustCompile(`^/c/the-planet-crafter/p/([A-Za-z0-9_]{1,64})/([A-Za-z0-9_]{1,80})$`)
	githubModPage       = regexp.MustCompile(`^/([A-Za-z0-9][A-Za-z0-9-]{0,38})/([A-Za-z0-9_.-]{1,100})(/releases(/tag/[A-Za-z0-9][A-Za-z0-9._+-]{0,95})?)?$`)
	errPackSource       = errors.New("enter a Planet Crafter mod page from Nexus Mods or Thunderstore, or a GitHub repository or release page")
)

// A source link is a user-provided reference. Parsing never opens the link,
// reads an archive, or declares that an installed DLL came from this page.
func canonicalPackSource(input string) (id, ref string, err error) {
	input = strings.TrimSpace(input)
	if len(input) > 512 || strings.ContainsAny(input, `%#\`) {
		return "", "", errPackSource
	}
	u, err := url.Parse(input)
	if err != nil || u.Scheme != "https" || u.User != nil || u.ForceQuery {
		return "", "", errPackSource
	}
	host := strings.ToLower(u.Host)
	path := strings.TrimSuffix(u.Path, "/")
	switch host {
	case "www.nexusmods.com", "nexusmods.com":
		if u.RawQuery != "" && u.RawQuery != "tab=files" && u.RawQuery != "tab=description" {
			return "", "", errPackSource
		}
		if match := nexusModPage.FindStringSubmatch(path); match != nil {
			return "@nexus:" + match[1], "https://www.nexusmods.com" + path, nil
		}
	case "thunderstore.io":
		if match := thunderstoreModPage.FindStringSubmatch(path); match != nil && u.RawQuery == "" {
			return "@thunderstore:" + strings.ToLower(match[1]+"/"+match[2]), "https://" + host + path + "/", nil
		}
	case "github.com":
		if match := githubModPage.FindStringSubmatch(path); match != nil && u.RawQuery == "" &&
			match[2] != "." && match[2] != ".." && !strings.HasSuffix(strings.ToLower(match[2]), ".git") {
			project := strings.ToLower(match[1] + "/" + match[2])
			return "@github:" + project, "https://" + host + "/" + project + match[3], nil
		}
	}
	return "", "", errPackSource
}

func validPackSourceLabel(label string) bool {
	return utf8.RuneCountInString(label) <= 80 && label == strings.TrimSpace(label) &&
		validPackText(label, false) && !strings.ContainsAny(label, `<>/\@`) &&
		strings.IndexFunc(label, func(r rune) bool {
			return unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
		}) == -1
}

func newPackSourceItem(sourceRef, label string) (packItem, error) {
	id, ref, err := canonicalPackSource(sourceRef)
	if err != nil {
		return packItem{}, err
	}
	label = strings.TrimSpace(label)
	if !validPackSourceLabel(label) {
		return packItem{}, errors.New("enter a mod name of up to 80 characters. Leave out links, paths and email addresses")
	}
	return packItem{ID: id, Role: "required", SourceRef: ref, Label: label}, nil
}
