package golang

import (
	"time"

	"valisgo/internal/artifact"
	"valisgo/internal/domain"
	"valisgo/internal/proxy"
)

type GoProtocol struct {
	packageStore     domain.PackageStore
	packageFileStore domain.PackageFileStore
	cacheService     *proxy.CacheService
	artifacts        *artifact.Service
}

type VersionInfo struct {
	Version string    `json:"Version"`
	Time    time.Time `json:"Time"`
}
