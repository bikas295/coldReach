// Package gmail sends email via Gmail SMTP using an App Password.
//
// Setup (one-time):
//  1. Enable 2-Step Verification on your Google account
//  2. Go to myaccount.google.com/apppasswords
//  3. Create a new App Password (select "Mail" + "Other")
//  4. Copy the 16-char password into GMAIL_APP_PASSWORD in .env
package gmail

import (
	"crypto/tls"
	"fmt"
	"net/smtp"
	"strings"
)

const (
	smtpHost = "smtp.gmail.com"
	smtpPort = "587"
)

// SendEmail sends a plain-text email via Gmail SMTP.
// fromAddr is your Gmail address (e.g. bikashboro@gmail.com).
// appPassword is the 16-char App Password (not your Google account password).
func SendEmail(fromAddr, appPassword, toAddr, subject, body string) error {
	if fromAddr == "" || appPassword == "" {
		return fmt.Errorf("gmail: GMAIL_ADDRESS and GMAIL_APP_PASSWORD must be set")
	}

	auth := smtp.PlainAuth("", fromAddr, appPassword, smtpHost)

	msg := buildMessage(fromAddr, toAddr, subject, body)

	addr := smtpHost + ":" + smtpPort

	// Use StartTLS (port 587)
	conn, err := smtp.Dial(addr)
	if err != nil {
		return fmt.Errorf("gmail: dial %s: %w", addr, err)
	}
	defer conn.Close()

	if err := conn.StartTLS(&tls.Config{ServerName: smtpHost}); err != nil {
		return fmt.Errorf("gmail: StartTLS: %w", err)
	}

	if err := conn.Auth(auth); err != nil {
		return fmt.Errorf("gmail: auth failed (check App Password): %w", err)
	}

	if err := conn.Mail(fromAddr); err != nil {
		return fmt.Errorf("gmail: MAIL FROM: %w", err)
	}
	if err := conn.Rcpt(toAddr); err != nil {
		return fmt.Errorf("gmail: RCPT TO: %w", err)
	}

	wc, err := conn.Data()
	if err != nil {
		return fmt.Errorf("gmail: DATA: %w", err)
	}

	if _, err := fmt.Fprint(wc, msg); err != nil {
		wc.Close()
		return fmt.Errorf("gmail: write message: %w", err)
	}

	if err := wc.Close(); err != nil {
		return fmt.Errorf("gmail: close data: %w", err)
	}

	return conn.Quit()
}

// buildMessage formats an RFC 2822 email message.
func buildMessage(from, to, subject, body string) string {
	var sb strings.Builder
	sb.WriteString("From: " + from + "\r\n")
	sb.WriteString("To: " + to + "\r\n")
	sb.WriteString("Subject: " + subject + "\r\n")
	sb.WriteString("MIME-Version: 1.0\r\n")
	sb.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	sb.WriteString("\r\n")
	// Normalize line endings
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\n", "\r\n")
	sb.WriteString(body)
	return sb.String()
}
