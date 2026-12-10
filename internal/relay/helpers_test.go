package relay

import (
	"math/big"
	"os"
)

type bigInt = big.Int

func statMode(p string) (os.FileMode, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return 0, err
	}
	return fi.Mode().Perm(), nil
}
