// Package managedimages serves the AWS-managed base image catalog.
//
// The catalog is read-only and identical in every account, so it is data
// rather than state: a snapshot recorded from the live service on 2026-07-30
// (#6), embedded here. Only the region varies, and it comes from the caller's
// own sigv4 credential scope, so a client that signs for eu-west-1 sees
// eu-west-1 ARNs and CreateMicrovmImage's baseImageArn resolves against the
// same region the client thinks it is in.
//
// This is also the reference implementation of an m80 resource package: it
// registers handlers on the server, owns its data, and exposes the one
// question other packages need to ask it (Has).
package managedimages

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/intentius/m80/internal/api"
	"github.com/intentius/m80/internal/paging"
)

// maxResults is the model's upper bound on maxResults for both operations.
const maxResults = 50

// image is one catalog entry. Timestamps are epoch seconds because that is
// what the service emits — recorded, not chosen.
type image struct {
	Name      string
	CreatedAt float64
	UpdatedAt float64
	Versions  []version
}

type version struct {
	Version   string
	Status    string
	CreatedAt float64
	UpdatedAt float64
	// Architectures is supportedCpuConfigurations.
	Architectures []string
}

// catalog is the recorded snapshot, plus version 3. Versions are newest
// first, matching the order the live service returned them.
//
// UNRECORDED: base-image-v3 — follow-the-guide
// Version 3 was released on 2026-11-11, after the recording, as the first to
// support x86_64. Its timestamps are that date and it is AVAILABLE. The
// recorded versions 0 and 1 list ARM_64 only: the guide says x86_64 starts
// at version 3. Versions 2 and 4 are not in the catalog.
var catalog = []image{{
	Name:      "al2023-1",
	CreatedAt: 1781833144.754,
	UpdatedAt: 1794355200,
	Versions: []version{
		{Version: "3", Status: "AVAILABLE", CreatedAt: 1794355200, UpdatedAt: 1794355200, Architectures: []string{"ARM_64", "X86_64"}},
		{Version: "1", Status: "AVAILABLE", CreatedAt: 1784165751.854, UpdatedAt: 1784165932.388, Architectures: []string{"ARM_64"}},
		{Version: "0", Status: "AVAILABLE", CreatedAt: 1781833144.754, UpdatedAt: 1781833325.185, Architectures: []string{"ARM_64"}},
	},
}}

// arn builds a managed image ARN. The account segment is the literal "aws",
// not a number: these images belong to the service, and the conformance
// normalizer preserves that spelling precisely because it distinguishes an
// AWS-owned resource from a caller-owned one.
func arn(region, name string) string {
	return "arn:aws:lambda:" + region + ":aws:microvm-image:" + name
}

// Has reports whether a base image ARN names something in the catalog for the
// region. CreateMicrovmImage validates against this (#8).
func Has(region, imageArn string) bool {
	for _, img := range catalog {
		if imageArn == arn(region, img.Name) {
			return true
		}
	}
	return false
}

// ResolveVersion names the catalog version of a base image a build uses.
// requested is the request's baseImageVersion: "N" or "N.0" names version
// N, and empty names the newest AVAILABLE version, which the developer
// guide says applies by default. ok is false when the image or the version
// is not in the catalog.
func ResolveVersion(region, imageArn, requested string) (string, bool) {
	for _, img := range catalog {
		if imageArn != arn(region, img.Name) {
			continue
		}
		want := strings.TrimSuffix(requested, ".0")
		for _, v := range img.Versions {
			if requested == "" && v.Status == "AVAILABLE" {
				return v.Version, true
			}
			if requested != "" && v.Version == want {
				return v.Version, true
			}
		}
	}
	return "", false
}

// Supports reports whether a catalog version of a base image builds for an
// architecture, by its supportedCpuConfigurations.
func Supports(region, imageArn, version, architecture string) bool {
	for _, img := range catalog {
		if imageArn != arn(region, img.Name) {
			continue
		}
		for _, v := range img.Versions {
			if v.Version != version {
				continue
			}
			for _, a := range v.Architectures {
				if a == architecture {
					return true
				}
			}
		}
	}
	return false
}

// Names lists the catalog entries, for error messages that want to say what
// is on offer.
func Names() []string {
	out := make([]string, 0, len(catalog))
	for _, img := range catalog {
		out = append(out, img.Name)
	}
	return out
}

// Register wires both list operations onto the server.
func Register(srv *api.Server) {
	srv.Register("ListManagedMicrovmImages", func(w http.ResponseWriter, r *http.Request) {
		region := api.RegionFromRequest(r)
		page, next, perr := paging.Slice(r.URL.Query(), paging.Standard, maxResults, "ListManagedMicrovmImages|"+region, catalog,
			// Managed images by name (list-sort-order).
			func(img image) string { return img.Name })
		if perr != nil {
			perr.Write(w)
			return
		}
		items := make([]any, 0, len(page))
		for _, img := range page {
			items = append(items, map[string]any{
				"imageArn":  arn(region, img.Name),
				"createdAt": img.CreatedAt,
				"updatedAt": img.UpdatedAt,
			})
		}
		api.WriteJSON(w, http.StatusOK, map[string]any{
			"items": items,
			// Explicit null when no page remains, not omitted: the recorded
			// response carries the member, and a client checking for it must
			// find it.
			"nextToken": paging.Next(next),
		})
	})

	srv.Register("ListManagedMicrovmImageVersions", func(w http.ResponseWriter, r *http.Request) {
		region := api.RegionFromRequest(r)
		identifier := r.PathValue("imageIdentifier")

		// The path carries a full ARN, but tolerate a bare name too: the ARN
		// is what the service documents and what the CLI sends, while a bare
		// name is the obvious thing for a human probing by hand.
		var found *image
		for i := range catalog {
			if identifier == arn(region, catalog[i].Name) || identifier == catalog[i].Name {
				found = &catalog[i]
				break
			}
		}
		if found == nil {
			api.WriteError(w, http.StatusNotFound, "ResourceNotFoundException",
				map[string]any{
					"message":      "Managed MicroVM image not found: " + identifier,
					"resourceId":   nil,
					"resourceType": nil,
				})
			return
		}

		page, next, perr := paging.Slice(r.URL.Query(), paging.Standard, maxResults, "ListManagedMicrovmImageVersions|"+region+"|"+found.Name, found.Versions,
			// Versions newest first, as the live service listed them
			// (list-sort-order).
			func(v version) string {
				n, _ := strconv.ParseInt(v.Version, 10, 64)
				return paging.Desc(n)
			})
		if perr != nil {
			perr.Write(w)
			return
		}
		items := make([]any, 0, len(page))
		for _, v := range page {
			cpus := make([]any, 0, len(v.Architectures))
			for _, a := range v.Architectures {
				cpus = append(cpus, map[string]any{"architecture": a})
			}
			items = append(items, map[string]any{
				"imageArn":                   arn(region, found.Name),
				"imageVersion":               v.Version,
				"status":                     v.Status,
				"supportedCpuConfigurations": cpus,
				"createdAt":                  v.CreatedAt,
				"updatedAt":                  v.UpdatedAt,
			})
		}
		api.WriteJSON(w, http.StatusOK, map[string]any{
			"items":     items,
			"nextToken": paging.Next(next),
		})
	})
}

// TrimARN returns the resource name from a managed image ARN, or the input
// unchanged when it is not one. Kept here so ARN spelling stays in one place.
func TrimARN(imageArn string) string {
	if i := strings.LastIndex(imageArn, ":microvm-image:"); i >= 0 {
		return imageArn[i+len(":microvm-image:"):]
	}
	return imageArn
}
