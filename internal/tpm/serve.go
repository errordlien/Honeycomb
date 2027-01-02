package tpm

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/google/go-tpm/tpm2/transport"
	"github.com/google/go-tpm/tpm2/transport/linuxtpm"
)

const (
	// Device is the chip by way of the kernel, which keeps its users apart.
	Device = "/dev/tpmrm0"
	// Port and TokenEnv are for Main, which answers Honeycomb's one question.
	Port     = "8096"
	TokenEnv = "HONEYCOMB_TPM_TOKEN"
	// wait is how long it stays for a question that doesn't come.
	wait = time.Minute
)

// Question is either a secret to lock or something locked to open.
type Question struct {
	Lock []byte  `json:"lock,omitempty"`
	Open *Locked `json:"open,omitempty"`
}

// Answer is what came of it.
type Answer struct {
	Locked *Locked `json:"locked,omitempty"`
	Secret []byte  `json:"secret,omitempty"`
	// Changed says the machine started differently, and Problem what else went wrong.
	Changed bool   `json:"changed,omitempty"`
	Problem string `json:"problem,omitempty"`
}

// Reply does what q asks with t.
func Reply(t transport.TPM, q Question) Answer {
	var a Answer
	var err error
	switch {
	case q.Open != nil:
		a.Secret, err = Open(t, q.Open)
	default:
		a.Locked, err = Lock(t, q.Lock)
	}
	if err != nil {
		a.Changed, a.Problem = errors.Is(err, ErrChanged), err.Error()
	}
	return a
}

// Main is what runs in a container of its own, the only one that gets the chip.
// It answers one question and ends. That comes over Honeycomb's own network, as
// Docker writes down what a container is started with and what it prints.
func Main() error {
	token := os.Getenv(TokenEnv)
	if len(token) < 32 {
		return errors.New(TokenEnv + " isn't set")
	}
	chip, err := linuxtpm.Open(Device)
	if err != nil {
		return err
	}
	defer chip.Close()
	ctx, done := context.WithTimeout(context.Background(), wait)
	defer done()
	srv := &http.Server{Addr: ":" + Port, ReadTimeout: 10 * time.Second, Handler: handler(token, chip, done)}
	go func() {
		<-ctx.Done()
		last, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		srv.Shutdown(last)
	}()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func handler(token string, chip transport.TPM, done func()) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var q Question
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&q); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(Reply(chip, q))
		done()
	})
}
