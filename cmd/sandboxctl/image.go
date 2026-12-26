package main

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/ursus161/shellcamp/internal/image"
)

// images runs the image commands. They work on files, the daemon doesn't have to run.
func images(args []string) error {
	if len(args) == 0 {
		return errors.New("image build or image verify?\n" + usage)
	}
	fs := flag.NewFlagSet("image "+args[0], flag.ExitOnError)
	root := fs.String("images", image.Root, "directory with the built images")
	force := fs.Bool("force", false, "build: replace a version that is already there")
	dbURL := fs.String("db", "", "build: also put the image in this database")
	fs.Parse(args[1:])
	switch args[0] {
	case "build":
		if fs.NArg() == 0 {
			return errors.New("which directory? e.g. images/ubuntu-base")
		}
		for _, dir := range fs.Args() {
			m, err := image.Build(dir, *root, *force)
			if err != nil {
				return err
			}
			if *dbURL != "" {
				if err := record(*dbURL, *root, m); err != nil {
					return err
				}
			}
			fmt.Printf("%s  %d MiB  %s\n", m.Name(), m.SizeBytes>>20, m.Digest)
		}
		return nil
	case "verify":
		names := fs.Args()
		if len(names) == 0 {
			var err error
			if names, err = image.List(*root); err != nil {
				return err
			}
		}
		var errs []error
		for _, name := range names {
			err := image.Verify(*root, name)
			if err == nil {
				fmt.Println(name, "ok")
			}
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}
	return errors.New("unknown command image " + args[0] + "\n" + usage)
}

// record adds the row of an image, or brings it up to date
func record(dbURL, root string, m image.Manifest) error {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	tag, err := conn.Exec(ctx, `
		INSERT INTO images (slug, version, description, base_image_id, rootfs_path, digest, size_bytes, status)
		SELECT $1, $2, $3, b.id, $5, $6, $7, 'ready'
		FROM (SELECT 1) x LEFT JOIN images b ON b.slug || ':' || b.version = $4
		WHERE $4 = '' OR b.id IS NOT NULL
		ON CONFLICT (slug, version) DO UPDATE SET description = excluded.description, base_image_id = excluded.base_image_id,
			rootfs_path = excluded.rootfs_path, digest = excluded.digest, size_bytes = excluded.size_bytes, status = 'ready', updated_at = now()`,
		m.Slug, m.Version, m.Description, m.Base, fmt.Sprintf("%s/%s/%s/rootfs", root, m.Slug, m.Version), m.Digest, m.SizeBytes)
	if err == nil && tag.RowsAffected() == 0 {
		err = fmt.Errorf("%s is not in the database, build it with -db first", m.Base)
	}
	return err
}
