package app

import (
	"fmt"
	"os"

	"mediad/internal/migrate"
)

// goodV1 is a valid legacy manifest used by the migration demo.
const goodV1 = `{
  "version": 1,
  "case": "case-migrate",
  "items": [
    {"id":"AN-000001","track":1,"ssrc":100,"kind":"gap","start":200,"length":12,
     "seq_lo":10,"seq_hi":12,"t_lo":200,"t_hi":212,"crc":"aa"}
  ]
}`

// badV1 fails at the adapt stage because of an unknown kind.
const badV1 = `{
  "version": 1,
  "case": "case-migrate-bad",
  "items": [
    {"id":"AN-000001","track":1,"ssrc":100,"kind":"not-a-real-kind","start":1,"length":1}
  ]
}`

// DemoMigration runs the v1->v2 migration against a fresh store and prints
// proof of either success (with rollback checksum equality) or failure
// (version pointer unchanged). It returns a non-nil error only when the
// demonstrated outcome does not match the expectation.
func DemoMigration(dir string, forceFail bool) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	store := migrate.NewStore(dir)
	legacy := goodV1
	if forceFail {
		legacy = badV1
	}
	const v1Name = "manifest.v1.json"
	if err := store.SeedLegacyV1(v1Name, []byte(legacy)); err != nil {
		return err
	}
	pointerBefore, err := store.Pointer()
	if err != nil {
		return err
	}

	res, err := store.MigrateV1ToV2([]byte(legacy))
	if forceFail {
		// Expect a staged failure and prove the pointer never moved.
		if err == nil {
			return fmt.Errorf("migration was expected to fail but succeeded")
		}
		pointerAfter, perr := store.Pointer()
		if perr != nil {
			return perr
		}
		fmt.Printf("migrate failure injected\n")
		fmt.Printf("failing stage error: %v\n", err)
		fmt.Printf("pointer before: %s\n", pointerBefore)
		fmt.Printf("pointer after:  %s\n", pointerAfter)
		if pointerAfter != pointerBefore {
			return fmt.Errorf("version pointer changed on failed migration: %s -> %s",
				pointerBefore, pointerAfter)
		}
		fmt.Println("status: OK (pointer unchanged, current version preserved)")
		return nil
	}
	if err != nil {
		return err
	}
	pointerAfter, err := store.Pointer()
	if err != nil {
		return err
	}
	fmt.Printf("migrate stages completed: %v\n", res.Stages)
	fmt.Printf("pointer before: %s\n", pointerBefore)
	fmt.Printf("pointer after:  %s\n", pointerAfter)

	// Roll back and prove the restored checksum equals the pre-migration one.
	restoredHash, err := store.Rollback()
	if err != nil {
		return err
	}
	rolledPointer, err := store.Pointer()
	if err != nil {
		return err
	}
	fmt.Printf("rollback pointer: %s\n", rolledPointer)
	fmt.Printf("pre-migration hash:  %s\n", res.PrevHash)
	fmt.Printf("post-rollback hash:  %s\n", restoredHash)
	if restoredHash != res.PrevHash {
		return fmt.Errorf("rollback checksum mismatch: %s != %s", restoredHash, res.PrevHash)
	}
	if rolledPointer != v1Name {
		return fmt.Errorf("rollback did not restore the v1 pointer: %s", rolledPointer)
	}
	fmt.Println("status: OK (rollback checksum identical, pointer restored)")
	return nil
}
