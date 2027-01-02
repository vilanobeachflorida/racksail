package identity

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// StepUpInput confirms it's the person, for sensitive actions: their
// password, here or at the outside directory they sign in with, a code from
// their authenticator app, a passkey, or the answer to a second step an
// add-on provides. Signing in again on an outside provider's page confirms
// it too, through BeginStepUpRedirect rather than this.
type StepUpInput struct {
	Password string `json:"password,omitempty" maxLength:"1024" doc:"The person's password: theirs on this panel, or theirs at the directory that provider names"`
	// Provider is the outside directory that checks Password, for people
	// who sign in through one.
	Provider   store.ID        `json:"provider,omitempty" doc:"The outside directory that checks the password, for people who sign in through one, as the method directory:<id> names it"`
	Code       string          `json:"code,omitempty" maxLength:"64" doc:"A code from the authenticator app, or the answer a second step from an add-on asked for"`
	Ceremony   string          `json:"ceremony,omitempty" doc:"The ceremony a passkey request or a second step from an add-on started"`
	Credential json.RawMessage `json:"credential,omitempty" doc:"The passkey's answer, as PublicKeyCredential.toJSON() gives it"`
}

// stepUpUser is who confirms it's them: the person, or the admin viewing
// the panel as them.
func (s *Service) stepUpUser(ctx context.Context, actor *auth.Actor) (*User, error) {
	if actor.Type != auth.ActorUser || actor.SessionID == "" {
		return nil, auth.ErrStepUpUnavailable.New()
	}
	id := actor.ID
	if actor.Impersonator != "" {
		id = actor.Impersonator
	}
	return s.User(ctx, id)
}

// BeginStepUpPasskey asks for one of the person's passkeys to confirm it's
// them. Starting a way to confirm it counts as a try from the address, as
// the answer does.
func (s *Service) BeginStepUpPasskey(ctx context.Context, actor *auth.Actor, origin string, client auth.Client) (string, json.RawMessage, error) {
	if err := s.limiter.take(client.IP); err != nil {
		return "", nil, err
	}
	u, err := s.stepUpUser(ctx, actor)
	if err != nil {
		return "", nil, err
	}
	options, data, err := s.beginAssertion(ctx, u, origin)
	if err != nil {
		return "", nil, err
	}
	return s.challenges.put(&challenge{user: u.ID, purpose: "passkey-step-up", data: data}), options, nil
}

// BeginStepUpMFA starts a second step the person has on from an add-on, to
// confirm it's them. It returns the ceremony to send back with the answer,
// and what to ask them. Each start may send them a code or a push, so it
// counts as a try from the address.
func (s *Service) BeginStepUpMFA(ctx context.Context, actor *auth.Actor, id store.ID, client auth.Client) (string, *auth.MFAChallenge, error) {
	if err := s.limiter.take(client.IP); err != nil {
		return "", nil, err
	}
	u, err := s.stepUpUser(ctx, actor)
	if err != nil {
		return "", nil, err
	}
	m, p, err := s.enabledMFA(ctx, u, id)
	if err != nil {
		return "", nil, err
	}
	ch, err := m.Challenge(ctx, mfaUser(u))
	if err != nil {
		return "", nil, auth.ErrProviderFailed.Wrap(err, "provider", p.Spec.Title, "reason", "it couldn't start the check")
	}
	return s.challenges.put(&challenge{user: u.ID, purpose: "mfa-step-up", method: string(p.ID), data: ch.State}), ch, nil
}

// BeginStepUpRedirect starts confirming it's the person by signing in again
// on the page of an outside provider they sign in with, which a provider
// that can is asked to make a new sign-in. It returns where to send the
// browser, and the state its cookie keeps until the browser comes back to
// callback, where CompleteProviderSignIn confirms the session it left from.
func (s *Service) BeginStepUpRedirect(ctx context.Context, actor *auth.Actor, id store.ID, callback string, client auth.Client) (redirect, state string, err error) {
	if err := s.limiter.take(client.IP); err != nil {
		return "", "", err
	}
	u, err := s.stepUpUser(ctx, actor)
	if err != nil {
		return "", "", err
	}
	if _, err := s.linkOf(ctx, u.ID, id); err != nil {
		return "", "", err
	}
	return s.beginRedirect(ctx, id, callback, &challenge{user: u.ID, purpose: "provider-step-up", session: store.ID(actor.SessionID)})
}

// StepUp confirms it's the person, which lets them take sensitive actions
// for the minutes the policy says. The session gets a new secret, as with
// every change of what it may do. Too many wrong answers in a row stop that
// for a while, in every session of theirs, and nothing else. An answer
// counts once something checked it: a password from someone who has none
// here can't be right, and isn't held against them.
func (s *Service) StepUp(ctx context.Context, actor *auth.Actor, in StepUpInput, client auth.Client, origin string) (*Issued, error) {
	if err := s.limiter.take(client.IP); err != nil {
		return nil, err
	}
	u, err := s.stepUpUser(ctx, actor)
	if err != nil {
		return nil, err
	}
	purpose := ""
	if in.Ceremony != "" {
		purpose = s.challenges.purposeOf(in.Ceremony)
	}
	// Too many wrong answers stop all but passkeys, as when signing in.
	if purpose != "passkey-step-up" {
		var done func()
		if u, done, err = s.confirming(ctx, u); err != nil {
			return nil, err
		}
		defer done()
	}
	how, checked, err := s.checkStepUp(ctx, u, in, purpose, origin)
	if auth.ErrPending.Is(err) {
		return nil, err
	}
	if err != nil {
		if checked {
			s.audit(ctx, actor, "auth.step_up", u.ID, u.Home, events.OutcomeFailed, "wrong "+how, "Confirm it's them")
			s.notConfirmed(ctx, u, client)
		}
		return nil, err
	}
	issued, err := s.stepUpSession(ctx, store.ID(actor.SessionID), u)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, actor, "auth.step_up", u.ID, u.Home, events.OutcomeSuccess, "", "Confirm it's them with "+how)
	actor.SteppedUpAt = issued.Session.SteppedUpAt
	if actor.Impersonator != "" {
		// The impersonated session keeps its own cookie; the parent's new
		// secret is only needed once the impersonation ends.
		return nil, nil
	}
	return issued, nil
}

// checkStepUp checks the person's answer. It says how they answered, and
// whether something checked the answer, so that only then does a wrong one
// count against them.
func (s *Service) checkStepUp(ctx context.Context, u *User, in StepUpInput, purpose, origin string) (how string, checked bool, err error) {
	switch {
	case purpose == "passkey-step-up":
		c, err := s.challenges.get(in.Ceremony, purpose)
		if err != nil {
			return "passkey", false, err
		}
		if !s.challenges.consume(in.Ceremony) || c.user != u.ID {
			return "passkey", false, auth.ErrChallengeExpired.New()
		}
		_, err = s.finishPasskey(ctx, u, c.data, in.Credential, origin)
		return "passkey", true, err
	case purpose == "mfa-step-up":
		return s.checkStepUpMFA(ctx, u, in)
	case in.Ceremony != "":
		return "", false, auth.ErrChallengeExpired.New()
	case in.Code != "":
		return "totp", true, s.checkTOTP(ctx, u, in.Code)
	case in.Password != "" && in.Provider != "":
		return s.checkDirectory(ctx, u, in.Provider, in.Password)
	case in.Password != "":
		if u.PasswordHash == "" {
			// Nothing here could match it, so it isn't held against them.
			return "password", false, auth.ErrNoPassword.New()
		}
		ok, _, err := auth.VerifyPassword(ctx, u.PasswordHash, in.Password)
		switch {
		case err != nil && !errors.Is(err, auth.ErrHashFormat):
			return "password", false, err
		case !ok:
			return "password", true, auth.ErrWrongPassword.New()
		}
		return "password", true, nil
	}
	return "", false, i18n.ErrBadRequest.New("reason", "send a password, a code, or the answer of a passkey or a second step")
}

// checkStepUpMFA checks the answer to a second step from an add-on that
// BeginStepUpMFA started. The check stays open while the person hasn't
// answered, for the screen to ask again.
func (s *Service) checkStepUpMFA(ctx context.Context, u *User, in StepUpInput) (string, bool, error) {
	c, err := s.challenges.get(in.Ceremony, "mfa-step-up")
	if err != nil {
		return "", false, err
	}
	if c.user != u.ID {
		return "", false, auth.ErrChallengeExpired.New()
	}
	m, p, err := s.enabledMFA(ctx, u, store.ID(c.method))
	if err != nil {
		return c.method, false, err
	}
	if err := m.Verify(ctx, mfaUser(u), c.data, in.Code); err != nil {
		if auth.ErrPending.Is(err) {
			return p.Spec.Title, false, err
		}
		s.challenges.fail(in.Ceremony)
		return p.Spec.Title, true, auth.ErrBadCode.New()
	}
	if !s.challenges.consume(in.Ceremony) {
		return p.Spec.Title, false, auth.ErrChallengeExpired.New()
	}
	return p.Spec.Title, true, nil
}

// checkDirectory checks a password with an outside directory the person
// signs in with, for the identity there that is linked to them. Only the
// directory's answer counts against them, not one it couldn't give.
func (s *Service) checkDirectory(ctx context.Context, u *User, id store.ID, password string) (string, bool, error) {
	l, err := s.linkOf(ctx, u.ID, id)
	if err != nil {
		return "", false, err
	}
	p, err := s.provider(ctx, id, "identity")
	if err != nil {
		return "", false, err
	}
	how := "password at " + p.Spec.Title
	ip, err := s.openIdentity(ctx, p)
	if err != nil {
		return how, false, err
	}
	pp, ok := ip.(auth.PasswordProvider)
	if !ok || ip.Method() != auth.MethodPassword {
		return how, false, i18n.ErrBadRequest.New("reason", p.Spec.Title+" signs people in on its own page; confirm it's you there")
	}
	username := l.Username
	if username == "" {
		username = u.Username
	}
	identity, err := pp.CheckPassword(ctx, username, password)
	switch {
	case auth.ErrBadCredentials.Is(err):
		return how, true, auth.ErrWrongPassword.New()
	case err != nil:
		return how, false, auth.ErrProviderFailed.Wrap(err, "provider", p.Spec.Title, "reason", "it couldn't check the password")
	case identity == nil || identity.Subject != l.Subject:
		// The name is someone else's there now.
		return how, true, auth.ErrWrongPassword.New()
	}
	return how, true, nil
}

// freshLeeway is how far apart a provider's clock and the panel's may be
// when it says when someone signed in.
const freshLeeway = 2 * time.Minute

// signedInSince reports whether a provider signed the person in since the
// browser left for its page, as far as clocks agree, when it says when it
// did. Saying nothing passes only when it wasn't asked for a new sign-in.
func (s *Service) signedInSince(c challenge, at time.Time) bool {
	if at.IsZero() {
		return !c.fresh
	}
	return !at.Before(c.started.Add(-freshLeeway)) && !at.After(s.now().Add(freshLeeway))
}

// stepUpThrough finishes confirming it's the person on a provider's page,
// which BeginStepUpRedirect started. The provider must have signed in the
// identity linked to whoever started, since they left for its page, and
// the session they started from, which the way back doesn't carry, gets
// the confirmation.
func (s *Service) stepUpThrough(ctx context.Context, c challenge, p *store.Object[ProviderSpec, ProviderStatus], identity *auth.ExternalIdentity, client auth.Client) (*ProviderReturn, error) {
	u, err := s.User(ctx, c.user)
	if err != nil {
		return nil, auth.ErrChallengeExpired.New()
	}
	if u.Disabled {
		return nil, auth.ErrDisabled.New()
	}
	actor := signInActor(u, u.Username, client)
	if identity == nil || identity.Subject == "" {
		return nil, auth.ErrProviderFailed.New("provider", p.Spec.Title, "reason", "it didn't say who signed in")
	}
	linked, err := s.opts.Store.LinkedUser(ctx, p.ID, identity.Subject)
	if err != nil && !store.ErrNotFound.Is(err) {
		return nil, err
	}
	if err != nil || linked != u.ID {
		s.audit(ctx, actor, "auth.step_up", u.ID, u.Home, events.OutcomeFailed, "signed in at "+p.Spec.Title+" as someone else", "Confirm it's them")
		s.notConfirmed(ctx, u, client)
		return nil, auth.ErrSomeoneElse.New("provider", p.Spec.Title)
	}
	// A sign-in from before, as in a browser left open, isn't the person
	// confirming it now. Nothing was guessed, so it doesn't count towards a
	// lockout.
	if !s.signedInSince(c, identity.SignedInAt) {
		s.audit(ctx, actor, "auth.step_up", u.ID, u.Home, events.OutcomeFailed, "didn't sign in again at "+p.Spec.Title, "Confirm it's them")
		return nil, auth.ErrNotSignedInAgain.New("provider", p.Spec.Title)
	}
	issued, err := s.stepUpSession(ctx, c.session, u)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, actor, "auth.step_up", u.ID, u.Home, events.OutcomeSuccess, "", "Confirm it's them at "+p.Spec.Title)
	ret := &ProviderReturn{SteppedUp: true}
	if issued.Session.ID == c.session {
		// Viewing as someone, the session keeps its own cookie.
		ret.Reissued = issued
	}
	return ret, nil
}

// stepUpSession confirms a session now, under a new secret, so a copy of
// its cookie from before gains nothing: the session itself, or the one it
// started from while it views the panel as someone, since the confirmation
// is then the impersonator's, u. It clears the wrong answers from before.
func (s *Service) stepUpSession(ctx context.Context, id store.ID, u *User) (*Issued, error) {
	x, err := s.opts.Store.Session(ctx, id)
	if err == nil && x.Parent != "" {
		x, err = s.opts.Store.Session(ctx, x.Parent)
	}
	if store.ErrNotFound.Is(err) || (err == nil && (x.User != u.ID || s.now().After(x.ExpiresAt))) {
		return nil, auth.ErrSessionExpired.New()
	}
	if err != nil {
		return nil, err
	}
	now := s.now()
	issued, err := s.newSecret(ctx, x, func(x *Session) { x.SteppedUpAt = now })
	if err != nil {
		return nil, err
	}
	s.confirms.forget(string(u.ID))
	return issued, nil
}

// linkOf returns the identity at a provider linked to a user.
func (s *Service) linkOf(ctx context.Context, user, provider store.ID) (*Link, error) {
	links, err := s.opts.Store.Links(ctx, user)
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		if l.Provider == provider {
			return l, nil
		}
	}
	return nil, notFound(string(provider))
}

// SteppedUp reports whether actor confirmed it's them recently enough for a
// sensitive action.
func (s *Service) SteppedUp(actor *auth.Actor) bool {
	return actor != nil && actor.SteppedUpWithin(s.Policy().StepUp(), s.now())
}

// recentProof refuses unless the person confirmed it's them in the minutes
// a confirmation lasts. Someone with no way to confirm it, as when no
// provider they sign in with can check them now, proves it by having
// signed in during them instead.
func (s *Service) recentProof(ctx context.Context, actor *auth.Actor) error {
	if s.SteppedUp(actor) {
		return nil
	}
	if len(s.StepUpMethods(ctx, actor)) > 0 {
		return auth.ErrStepUpRequired.New()
	}
	window := s.Policy().StepUp()
	if !actor.SignedInAt.IsZero() && s.now().Sub(actor.SignedInAt) <= window {
		return nil
	}
	return auth.ErrSignInAgain.New("minutes", int(window/time.Minute))
}

// RequireStepUp refuses a sensitive action from someone in the panel
// unless they confirmed it's them recently. API tokens are scoped to what
// they may do instead, and can't confirm anything; what they mustn't do at
// all refuses them itself (requirePerson).
func (s *Service) RequireStepUp(actor *auth.Actor) error {
	switch {
	case actor == nil:
		return i18n.ErrUnauthenticated.New()
	case actor.Type != auth.ActorUser:
		return nil
	case !s.SteppedUp(actor):
		return auth.ErrStepUpRequired.New()
	}
	return nil
}

// StepUpMethods lists how the person can confirm it's them: password, totp
// and passkey; mfa:<id> for a second step from an add-on they have on;
// directory:<id> for their password at an outside directory they sign in
// with; and redirect:<id> for signing in again on the page of an outside
// provider they sign in with. Providers that are off or gone are left out.
func (s *Service) StepUpMethods(ctx context.Context, actor *auth.Actor) []string {
	u, err := s.stepUpUser(ctx, actor)
	if err != nil {
		return []string{}
	}
	out := []string{}
	if u.PasswordHash != "" {
		out = append(out, "password")
	}
	if u.TOTP {
		out = append(out, "totp")
	}
	if keys, err := s.opts.Store.Passkeys(ctx, u.ID); err == nil && len(keys) > 0 {
		out = append(out, "passkey")
	}
	if enabled, err := s.opts.Store.MFAMethods(ctx, u.ID); err == nil {
		for _, e := range enabled {
			if _, err := s.provider(ctx, store.ID(e.Method), "mfa"); err == nil {
				out = append(out, "mfa:"+e.Method)
			}
		}
	}
	links, err := s.opts.Store.Links(ctx, u.ID)
	if err != nil {
		return out
	}
	for _, l := range links {
		p, err := s.provider(ctx, l.Provider, "identity")
		if err != nil {
			continue
		}
		ip, err := s.openIdentity(ctx, p)
		if err != nil {
			s.opts.Log.Warn("a sign-in provider can't be opened", "provider", p.ID, "error", err)
			continue
		}
		if _, ok := ip.(auth.PasswordProvider); ok && ip.Method() == auth.MethodPassword {
			out = append(out, "directory:"+string(p.ID))
		} else if _, ok := ip.(auth.RedirectProvider); ok && ip.Method() == auth.MethodRedirect {
			out = append(out, "redirect:"+string(p.ID))
		}
	}
	return out
}

// StepUpTitles names the methods StepUpMethods lists that providers give,
// by method, as their providers are called.
func (s *Service) StepUpTitles(ctx context.Context, methods []string) map[string]string {
	return s.methodTitles(ctx, methods)
}
