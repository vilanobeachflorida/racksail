package capabilities

import "context"

// Mail is mail.sending: the server's own mail server as the way the
// platform's mail goes out, its notifications, security alerts and
// customer emails, when no mail relay is set up for them. The mail module
// provides it; the panel's notifications use it.
var Mail = Define[PlatformMail](Info{
	Name: "mail.sending", Title: "Sending the platform's mail",
	Description: "Lets the panel send its notifications, alerts and customer emails through the server's own mail server when no relay is set up.",
})

// PlatformMail is where the panel submits the mail it sends itself.
type PlatformMail interface {
	// Submission says where to submit the panel's mail on this server, as
	// whom and from which address. The mail server signs it as the
	// address's domain does and delivers it.
	Submission(ctx context.Context) (MailSubmission, error)
}

// Connection security of a mail submission.
const (
	SubmissionSTARTTLS = "starttls"
	SubmissionTLS      = "tls"
	// SubmissionNone is plain text, only ever to a server on this machine.
	SubmissionNone = "none"
)

// MailSubmission is a mail server the panel submits its mail to.
type MailSubmission struct {
	// Host and Port are where the server listens for submissions, such as
	// localhost and 587.
	Host string
	Port int
	// Security is starttls, tls or none.
	Security string
	// Username and Password sign the panel in, when the server asks.
	Username string
	Password string
	// From is the address the panel's mail comes from, such as
	// racksail@server.example.com, and FromName the name shown with it;
	// the brand's name when empty.
	From     string
	FromName string
	// HELO is the name the panel greets the server with.
	HELO string
}
