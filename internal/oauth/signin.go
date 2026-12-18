package oauth

// IdP is the alias of an identity provider on the realm: the value of
// Keycloak's kc_idp_hint, which sends the browser to that provider at once.
type IdP string

// The identity providers of the realm. The aliases are the portal's.
const (
	Google    IdP = "google"
	GitHub    IdP = "github"
	Microsoft IdP = "microsoft"
	// EmailPassword has no alias: the sign-in link carries no kc_idp_hint
	// and Keycloak shows its own email and password form.
	EmailPassword IdP = ""
)

// Choice is one way to sign in, one button of the sign-in page.
type Choice struct {
	Label string
	IdP   IdP
}

// SignInChoices are the buttons of the sign-in page, in order.
var SignInChoices = []Choice{
	{"Google", Google},
	{"GitHub", GitHub},
	{"Microsoft", Microsoft},
	{"Email and password", EmailPassword},
}
