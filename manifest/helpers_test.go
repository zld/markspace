package manifest

import "os"

func readFileHelper(path string) ([]byte, error) { return os.ReadFile(path) }
