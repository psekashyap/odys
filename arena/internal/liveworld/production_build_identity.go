package liveworld

import (
	"context"
	"fmt"
	"runtime/debug"
)

type debugExecutableBuildIdentitySource struct {
	readBuildInfo func() (*debug.BuildInfo, bool)
}

func (s debugExecutableBuildIdentitySource) Read(
	ctx context.Context,
) (executableBuildIdentity, error) {
	if ctx == nil {
		return executableBuildIdentity{}, fmt.Errorf(
			"build identity context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return executableBuildIdentity{}, fmt.Errorf(
			"build identity read canceled",
		)
	}

	reader := s.readBuildInfo

	if reader == nil {
		reader = debug.ReadBuildInfo
	}

	info, ok := reader()

	if !ok || info == nil {
		return executableBuildIdentity{}, fmt.Errorf(
			"executable build metadata is unavailable",
		)
	}

	var (
		revision     string
		revisionSeen bool

		modified     bool
		modifiedSeen bool
	)

	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			if revisionSeen {
				return executableBuildIdentity{}, fmt.Errorf(
					"duplicate executable VCS revision",
				)
			}

			revisionSeen = true
			revision = setting.Value

		case "vcs.modified":
			if modifiedSeen {
				return executableBuildIdentity{}, fmt.Errorf(
					"duplicate executable VCS modified flag",
				)
			}

			modifiedSeen = true

			switch setting.Value {
			case "true":
				modified = true
			case "false":
				modified = false
			default:
				return executableBuildIdentity{}, fmt.Errorf(
					"invalid executable VCS modified flag",
				)
			}
		}
	}

	if !revisionSeen {
		return executableBuildIdentity{}, fmt.Errorf(
			"executable VCS revision is unavailable",
		)
	}

	if err := validateBuildProvenanceRevision(
		revision,
	); err != nil {
		return executableBuildIdentity{}, fmt.Errorf(
			"executable VCS revision is invalid",
		)
	}

	if !modifiedSeen {
		return executableBuildIdentity{}, fmt.Errorf(
			"executable VCS modified flag is unavailable",
		)
	}

	return executableBuildIdentity{
		Revision: revision,
		Modified: modified,
	}, nil
}
