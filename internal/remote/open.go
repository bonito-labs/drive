package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sync"
	"time"
)

// Config names a storage: a Supabase project by its URL, or a bucket in S3, R2
// or MinIO by its Address.
type Config struct {
	URL    string // https://REF.supabase.co
	Key    string // the secret key of the project, or its service_role key
	Bucket string // "bonito" unless it is set

	Address      string // s3://NAME/FOLDER?region=R&endpoint=URL
	AccessKey    string
	SecretKey    string
	SessionToken string // only for keys that last a short time

	Folder string // in the bucket, for more than one Bonito
}

// Open does not use the network, so that a computer can start offline. Before
// the first use of a storage, and when its settings change, call Check.
func Open(ctx context.Context, c Config) (Objects, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A nil *s3 in an Objects would not be nil.
	if c.URL != "" && c.Address != "" {
		return nil, errors.New("give either a Supabase project or an S3 bucket, not both")
	} else if c.URL != "" {
		s, err := openSupabase(c)
		if err != nil {
			return nil, err
		}
		return s, nil
	} else if c.Address != "" {
		b, err := openS3(c)
		if err != nil {
			return nil, err
		}
		return b, nil
	}
	return nil, errors.New("the storage is missing. Give the URL of a Supabase project, or the address of an S3 bucket")
}

const noCreate = "this storage lets two computers overwrite each other's changes, so Bonito cannot use it. Supabase, AWS S3, Cloudflare R2 and MinIO work"

// Check makes sure that the keys work, that the storage is private and that it
// does what Objects promises, above all that only one computer can create a
// name. In a Supabase project it makes the bucket if there is none.
func Check(ctx context.Context, o Objects) (err error) {
	service, _ := o.(interface {
		prepare(context.Context) error
		confirm(ctx context.Context, name string) error
	})
	if service != nil {
		if err := service.prepare(ctx); err != nil {
			return err
		}
	}
	name := Scratch[0] + rand.Text()
	if _, err := o.Get(ctx, name, 0, -1); err == nil {
		return errors.New("the storage has an object that nobody made, so Bonito cannot use it")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if gone := o.Delete(ctx, name); err == nil {
			err = gone
		}
	}()
	var racers [4]error
	var group sync.WaitGroup
	for i := range racers {
		group.Go(func() { racers[i] = o.Create(ctx, name, fmt.Append(nil, "racer ", i)) })
	}
	group.Wait()
	winner := -1
	for i, err := range racers {
		if err == nil && winner >= 0 {
			return errors.New(noCreate)
		} else if err == nil {
			winner = i
		} else if !errors.Is(err, ErrExists) {
			return err
		}
	}
	if winner < 0 {
		return errors.New("the storage says that a new name is taken, so Bonito cannot use it")
	}
	if err := holds(ctx, o, name, fmt.Append(nil, "racer ", winner)); err != nil {
		return err
	}
	if service != nil {
		if err := service.confirm(ctx, name); err != nil {
			return err
		}
	}
	next := []byte("the next content")
	if err := o.Put(ctx, name, next); err != nil {
		return err
	} else if err := holds(ctx, o, name, next); err != nil {
		return err
	}
	seen := false
	if err := o.List(ctx, name, "", func(o Object) error {
		seen = seen || o.Name == name && o.Size == int64(len(next))
		return nil
	}); err != nil {
		return err
	} else if !seen {
		return errBadList
	}
	return nil
}

func holds(ctx context.Context, o Objects, name string, want []byte) error {
	r, err := o.Get(ctx, name, 0, -1)
	if err != nil {
		return err
	}
	defer r.Close()
	got, err := io.ReadAll(io.LimitReader(r, 1<<10))
	if err != nil {
		return err
	} else if !bytes.Equal(got, want) {
		return errors.New("the storage does not return what was stored last, so Bonito cannot use it")
	}
	return nil
}
