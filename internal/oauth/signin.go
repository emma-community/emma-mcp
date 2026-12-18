package oauth

import (
	"fmt"
	"html/template"
	"net/http"

	"golang.org/x/oauth2"
)

// IDP is the alias of an identity provider on the realm: the value of
// Keycloak's kc_idp_hint, which sends the browser to that provider at once.
type IDP string

// The identity providers of the realm. The aliases are the portal's.
const (
	Google    IDP = "google"
	GitHub    IDP = "github"
	Microsoft IDP = "microsoft"
	// EmailPassword has no alias: the sign-in link carries no kc_idp_hint
	// and Keycloak shows its own email and password form.
	EmailPassword IDP = ""
)

// Choice is one way to sign in, one button of the sign-in page.
type Choice struct {
	Label string
	IDP   IDP
}

// SignInChoices are the buttons of the sign-in page, in order.
var SignInChoices = []Choice{
	{"Google", Google},
	{"GitHub", GitHub},
	{"Microsoft", Microsoft},
	{"Email and password", EmailPassword},
}

// signInPage is the page of the loopback server that offers the choices: one
// link per choice to the realm's authorization endpoint. All links carry the
// login's one state and PKCE challenge, so any of them can be used, and the
// page can be loaded again, until the callback takes the login.
type signInPage struct {
	Title string
	Links []signInLink
}

type signInLink struct{ Label, URL string }

func newSignInPage(r Realm, cfg *oauth2.Config, state, verifier string) signInPage {
	p := signInPage{Title: fmt.Sprintf("Sign in to emma (%s)", r.Contour.Name)}
	for _, c := range SignInChoices {
		opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier)}
		if c.IDP != EmailPassword {
			opts = append(opts, oauth2.SetAuthURLParam("kc_idp_hint", string(c.IDP)))
		}
		p.Links = append(p.Links, signInLink{Label: c.Label, URL: cfg.AuthCodeURL(state, opts...)})
	}
	return p
}

// ServeHTTP renders the page: HTML that is not cached, not framed, and may
// load nothing and run no script.
func (p signInPage) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	h.Set("X-Frame-Options", "DENY")
	_ = signInTemplate.Execute(w, p) // a write error is the browser's, which went away
}

var signInTemplate = template.Must(template.New("signin").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>
body { font-family: system-ui, sans-serif; max-width: 22rem; margin: 4rem auto; padding: 0 1rem; }
h1 { font-size: 1.25rem; }
a { display: block; margin: .5rem 0; padding: .7rem 1rem; border: 1px solid gray; border-radius: .4rem; color: inherit; text-align: center; text-decoration: none; }
a:hover { background: #eee; }
</style>
</head>
<body>
<h1>{{.Title}}</h1>
{{range .Links}}<a href="{{.URL}}">{{.Label}}</a>
{{end}}</body>
</html>
`))
