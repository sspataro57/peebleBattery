package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/smtp"
	"os"
	"sync"
	"time"
)

// BatteryState mirrors the JSON payload sent by the BatteryCallback Pebble watchapp.
// See https://github.com/StefanBauwens/BatteryCallback
//
//	{"charge_percent":30,"is_charging":false,"is_plugged":false}
type BatteryState struct {
	ChargePercent int  `json:"charge_percent"`
	IsCharging    bool `json:"is_charging"`
	IsPlugged     bool `json:"is_plugged"`
}

const (
	lowThreshold  = 20 // remind at or below this while NOT charging
	highThreshold = 80 // remind at or above this while charging
)

type mail struct{ subject, body string }

// alerter holds the most recent battery reading and re-evaluates it on a timer,
// because the watch only POSTs on status changes — it may never report exactly
// 20% or 80%. While the battery sits in a threshold band it sends a reminder on
// a fixed cadence (every 10 min charged, every hour low). Leaving a band resets
// that band's timer so the next entry alerts promptly.
type alerter struct {
	mu        sync.Mutex
	lastState BatteryState
	haveState bool
	lastHigh  time.Time // last "charged" reminder
	lastLow   time.Time // last "low battery" reminder

	highInterval time.Duration
	lowInterval  time.Duration
	tick         time.Duration

	smtpHost string
	smtpPort string
	smtpUser string
	smtpPass string
	mailFrom string
	mailTo   string
}

// update stores the latest reading from a watch callback.
func (a *alerter) update(b BatteryState) {
	a.mu.Lock()
	a.lastState = b
	a.haveState = true
	a.mu.Unlock()
}

// evaluate checks the stored state against the thresholds and sends any due
// reminders. It does the time bookkeeping under the lock, then sends mail
// outside the lock so SMTP I/O never blocks incoming callbacks.
func (a *alerter) evaluate() {
	a.mu.Lock()
	var pending []mail
	if a.haveState {
		b := a.lastState
		now := time.Now()

		// Charged: charging on and >= 80% -> remind every highInterval.
		if b.IsCharging && b.ChargePercent >= highThreshold {
			if now.Sub(a.lastHigh) >= a.highInterval {
				a.lastHigh = now
				pending = append(pending, mail{"Pebble charged",
					fmt.Sprintf("Pebble battery at %d%% and charging — you can unplug.", b.ChargePercent)})
			}
		} else {
			a.lastHigh = time.Time{} // left the band; re-arm
		}

		// Low: not charging and <= 20% -> remind every lowInterval.
		if !b.IsCharging && b.ChargePercent <= lowThreshold {
			if now.Sub(a.lastLow) >= a.lowInterval {
				a.lastLow = now
				pending = append(pending, mail{"Pebble low battery",
					fmt.Sprintf("Pebble battery at %d%% and not charging — time to charge.", b.ChargePercent)})
			}
		} else {
			a.lastLow = time.Time{} // left the band; re-arm
		}
	}
	a.mu.Unlock()

	for _, m := range pending {
		log.Printf("ALERT: %s — %s", m.subject, m.body)
		if err := a.sendEmail(m.subject, m.body); err != nil {
			log.Printf("email error: %v", err)
		}
	}
}

// loop drives the reminder cadence independently of when the watch reports.
func (a *alerter) loop() {
	t := time.NewTicker(a.tick)
	defer t.Stop()
	for range t.C {
		a.evaluate()
	}
}

func (a *alerter) sendEmail(subject, body string) error {
	if a.smtpHost == "" || a.mailTo == "" {
		log.Printf("email skipped: SMTP_HOST/MAIL_TO not set")
		return nil
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "From: %s\r\n", a.mailFrom)
	fmt.Fprintf(&buf, "To: %s\r\n", a.mailTo)
	fmt.Fprintf(&buf, "Subject: %s\r\n", subject)
	fmt.Fprintf(&buf, "MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n")
	buf.WriteString(body)

	addr := a.smtpHost + ":" + a.smtpPort
	var auth smtp.Auth
	if a.smtpUser != "" {
		// smtp.SendMail negotiates STARTTLS automatically when the server
		// advertises it (Gmail on 587 does), so AUTH happens over TLS.
		auth = smtp.PlainAuth("", a.smtpUser, a.smtpPass, a.smtpHost)
	}
	return smtp.SendMail(addr, auth, a.mailFrom, []string{a.mailTo}, buf.Bytes())
}

func (a *alerter) batteryHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var b BatteryState
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	log.Printf("battery callback: %d%% charging=%t plugged=%t", b.ChargePercent, b.IsCharging, b.IsPlugged)
	a.update(b)
	a.evaluate() // act promptly on a fresh reading instead of waiting for the next tick
	w.WriteHeader(http.StatusNoContent)
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
		log.Printf("invalid duration %s=%q, using %s", key, v, fallback)
	}
	return fallback
}

func main() {
	a := &alerter{
		highInterval: envDuration("HIGH_INTERVAL", 10*time.Minute),
		lowInterval:  envDuration("LOW_INTERVAL", time.Hour),
		tick:         envDuration("TICK", time.Minute),
		smtpHost:     env("SMTP_HOST", "smtp.gmail.com"),
		smtpPort:     env("SMTP_PORT", "587"),
		smtpUser:     os.Getenv("SMTP_USER"),
		smtpPass:     os.Getenv("SMTP_PASSWORD"),
		mailFrom:     os.Getenv("MAIL_FROM"),
		mailTo:       os.Getenv("MAIL_TO"),
	}
	if a.mailFrom == "" {
		a.mailFrom = a.smtpUser // default the From header to the SMTP login
	}
	go a.loop()

	mux := http.NewServeMux()
	mux.HandleFunc("/battery", a.batteryHandler)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})

	port := env("PORT", "8080")
	log.Printf("peebleBattery listening on :%s — alerts %s -> %s | charged>=%d%% every %s, low<=%d%% every %s",
		port, a.mailFrom, a.mailTo, highThreshold, a.highInterval, lowThreshold, a.lowInterval)
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Fatal(srv.ListenAndServe())
}
