package main

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The fields of an SPDX 2.3 document that are used here.
type spdxDocument struct {
	SPDXVersion       string             `json:"spdxVersion"`
	DataLicense       string             `json:"dataLicense"`
	SPDXID            string             `json:"SPDXID"`
	Name              string             `json:"name"`
	DocumentNamespace string             `json:"documentNamespace"`
	CreationInfo      spdxCreation       `json:"creationInfo"`
	Packages          []spdxPackage      `json:"packages"`
	Relationships     []spdxRelationship `json:"relationships"`
	Extracted         []spdxExtracted    `json:"hasExtractedLicensingInfos,omitempty"`
}

type spdxCreation struct {
	Created  string   `json:"created"`
	Creators []string `json:"creators"`
}

type spdxPackage struct {
	SPDXID           string         `json:"SPDXID"`
	Name             string         `json:"name"`
	VersionInfo      string         `json:"versionInfo,omitempty"`
	PackageFileName  string         `json:"packageFileName,omitempty"`
	DownloadLocation string         `json:"downloadLocation"`
	FilesAnalyzed    bool           `json:"filesAnalyzed"`
	LicenseConcluded string         `json:"licenseConcluded"`
	LicenseDeclared  string         `json:"licenseDeclared"`
	CopyrightText    string         `json:"copyrightText"`
	Checksums        []spdxChecksum `json:"checksums,omitempty"`
	ExternalRefs     []spdxRef      `json:"externalRefs,omitempty"`
}

type spdxChecksum struct {
	Algorithm string `json:"algorithm"`
	Value     string `json:"checksumValue"`
}

type spdxRef struct {
	Category string `json:"referenceCategory"`
	Type     string `json:"referenceType"`
	Locator  string `json:"referenceLocator"`
}

type spdxRelationship struct {
	Element string `json:"spdxElementId"`
	Type    string `json:"relationshipType"`
	Related string `json:"relatedSpdxElement"`
}

type spdxExtracted struct {
	LicenseID string `json:"licenseId"`
	Text      string `json:"extractedText"`
}

var (
	notInID = regexp.MustCompile(`[^A-Za-z0-9.-]+`)
	sumLine = regexp.MustCompile(`^([0-9a-f]{64}) [ *](\S+)$`)
)

// spdx describes a release: the program, what is inside it, and the archives
// named in sums, which is the text of SHA256SUMS. Without a repository it
// names no place to download them.
func spdx(components []component, version string, created time.Time, sums, repository string) (spdxDocument, error) {
	const none = "NOASSERTION"
	namespace, releases := "https://spdx.org/spdxdocs/bonito-", ""
	if repository != "" {
		namespace = "https://github.com/" + repository + "/spdx/"
		releases = "https://github.com/" + repository + "/releases/download/v" + version + "/"
	}
	doc := spdxDocument{
		SPDXVersion: "SPDX-2.3", DataLicense: "CC0-1.0", SPDXID: "SPDXRef-DOCUMENT", Name: "bonito-" + version,
		CreationInfo: spdxCreation{created.Format("2006-01-02T15:04:05Z"), []string{"Organization: Bonito Labs", "Tool: bonito-notices"}},
		Packages: []spdxPackage{{SPDXID: "SPDXRef-bonito", Name: "bonito", VersionInfo: version, DownloadLocation: none,
			LicenseConcluded: "Apache-2.0", LicenseDeclared: "Apache-2.0", CopyrightText: none}},
		Relationships: []spdxRelationship{{"SPDXRef-DOCUMENT", "DESCRIBES", "SPDXRef-bonito"}},
	}
	add := func(p spdxPackage, element, kind, related string) {
		doc.Packages = append(doc.Packages, p)
		doc.Relationships = append(doc.Relationships, spdxRelationship{element, kind, related})
	}
	for _, c := range components {
		id := "SPDXRef-" + notInID.ReplaceAllString(c.name+"-"+c.version, "-")
		license := strings.Join(c.licenses, " AND ")
		p := spdxPackage{SPDXID: id, Name: c.name, VersionInfo: c.version, DownloadLocation: none,
			LicenseConcluded: license, LicenseDeclared: license, CopyrightText: none}
		if c.purl != "" {
			p.ExternalRefs = []spdxRef{{"PACKAGE-MANAGER", "purl", c.purl}}
		}
		add(p, "SPDXRef-bonito", "CONTAINS", id)
		if i := slices.Index(c.licenses, publicDomain); i >= 0 && len(doc.Extracted) == 0 {
			var texts []string
			for _, f := range c.files {
				if slices.Contains(classify(f.text), publicDomain) {
					texts = append(texts, f.text)
				}
			}
			doc.Extracted = []spdxExtracted{{publicDomain, strings.Join(texts, "\n")}}
		}
	}
	archives := 0
	seen := make(map[string]bool)
	digest := sha256.New()
	for line := range strings.Lines(sums) {
		m := sumLine.FindStringSubmatch(strings.TrimRight(line, "\r\n"))
		if m == nil {
			return doc, fmt.Errorf("not a line of SHA256SUMS: %q", line)
		}
		name := m[2]
		id := "SPDXRef-archive-" + notInID.ReplaceAllString(name, "-")
		if seen[id] {
			return doc, fmt.Errorf("duplicate entry for %q in SHA256SUMS", name)
		}
		seen[id] = true
		// release.sh appends these after creating the SBOM. Only the
		// archive rows contribute to its packages and namespace.
		switch name {
		case "bonito_" + version + ".spdx.json", "install.sh", "bonito.rb":
			continue
		}
		if !strings.HasPrefix(name, "bonito_"+version+"_") ||
			!(strings.HasSuffix(name, ".zip") || strings.HasSuffix(name, ".tar.gz")) {
			return doc, fmt.Errorf("%q is not a Bonito %s archive", name, version)
		}
		archives++
		digest.Write([]byte(line))
		location := none
		if releases != "" {
			location = releases + name
		}
		add(spdxPackage{SPDXID: id, Name: name, VersionInfo: version, PackageFileName: name, DownloadLocation: location,
			LicenseConcluded: none, LicenseDeclared: "Apache-2.0", CopyrightText: none,
			Checksums: []spdxChecksum{{"SHA256", m[1]}}}, id, "GENERATED_FROM", "SPDXRef-bonito")
		doc.Relationships = append(doc.Relationships, spdxRelationship{"SPDXRef-DOCUMENT", "DESCRIBES", id})
	}
	if archives == 0 {
		return doc, fmt.Errorf("SHA256SUMS names no archive")
	}
	doc.DocumentNamespace = fmt.Sprintf("%s%s-%x", namespace, version, digest.Sum(nil))
	return doc, nil
}
