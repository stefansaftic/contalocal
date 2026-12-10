// Package catalog holds the product, image and data-center catalog.
//
// The image and data-center entries below were captured from the public API of the
// emulated VPS provider. Product CPU/RAM values are approximate; the product ids, names
// and disk sizes come from the public API documentation. Add-on ids remain
// placeholders because they are only visible on an existing instance.
package catalog

// Image is a standard (non-custom) OS image.
type Image struct {
	ID, Name, Description, OSType, Version string
	DockerImage                            string // used by the docker runtime driver
	SizeMb                                 int
	GPU                                    bool
}

// DataCenter is one entry of GET /v1/data-centers.
type DataCenter struct {
	Slug, Name, RegionName, RegionSlug string
	Capabilities                       []string
	S3URL                              string
}

// Regions maps a region code to {region name, default data center name}.
// Shared by all services so instances and private networks agree.
var Regions = map[string][2]string{ // code -> {regionName, dataCenter}
	"EU":         {"European Union", "European Union 1"},
	"US-central": {"United States (Central)", "United States (Central) 1"},
	"US-east":    {"United States (East)", "United States (East) 1"},
	"US-west":    {"United States (West)", "United States (West) 1"},
	"SIN":        {"Asia (Singapore)", "Asia (Singapore) 1"},
	"UK":         {"United Kingdom", "United Kingdom"},
	"AUS":        {"Australia (Sydney)", "Sydney"},
	"JPN":        {"Asia (Japan)", "Tokyo"},
	"IND":        {"Asia (India)", "Asia (India)"},
}

// DataCenters is the real GET /v1/data-centers list (15 entries).
var DataCenters = []DataCenter{
	{Slug: "EU1", Name: "European Union 1", RegionName: "European Union", RegionSlug: "EU", Capabilities: []string{"VPS", "VDS"}},
	{Slug: "EU2", Name: "European Union 2", RegionName: "European Union", RegionSlug: "EU", Capabilities: []string{"VPS", "VDS", "Object-Storage", "Private-Networking"}, S3URL: "https://eu2.s3.contalocal.internal"},
	{Slug: "EU3", Name: "European Union 3", RegionName: "European Union", RegionSlug: "EU", Capabilities: []string{"VPS", "VDS", "Private-Networking"}},
	{Slug: "EU4", Name: "European Union 4", RegionName: "European Union", RegionSlug: "EU", Capabilities: []string{"VPS", "VDS", "Private-Networking"}},
	{Slug: "USC1", Name: "United States (Central) 1", RegionName: "United States (Central)", RegionSlug: "US-central", Capabilities: []string{"VPS", "VDS", "Object-Storage", "Private-Networking"}, S3URL: "https://usc1.s3.contalocal.internal"},
	{Slug: "USE1", Name: "United States (East) 1", RegionName: "United States (East)", RegionSlug: "US-east", Capabilities: []string{"VPS", "VDS", "Private-Networking"}},
	{Slug: "USE2", Name: "United States (East) 2", RegionName: "United States (East)", RegionSlug: "US-east", Capabilities: []string{"VPS", "VDS", "Private-Networking"}},
	{Slug: "USW1", Name: "United States (West) 1", RegionName: "United States (West)", RegionSlug: "US-west", Capabilities: []string{"VPS", "VDS", "Private-Networking"}},
	{Slug: "SIN1", Name: "Asia (Singapore) 1", RegionName: "Asia (Singapore)", RegionSlug: "SIN", Capabilities: []string{"VPS", "VDS", "Object-Storage", "Private-Networking"}, S3URL: "https://sin1.s3.contalocal.internal"},
	{Slug: "SIN2", Name: "Asia (Singapore) 2", RegionName: "Asia (Singapore)", RegionSlug: "SIN", Capabilities: []string{"VPS", "VDS", "Private-Networking"}},
	{Slug: "SIN3", Name: "Asia (Singapore) 3", RegionName: "Asia (Singapore)", RegionSlug: "SIN", Capabilities: []string{"VPS", "VDS", "Private-Networking"}},
	{Slug: "UK1", Name: "United Kingdom", RegionName: "United Kingdom", RegionSlug: "UK", Capabilities: []string{"VPS", "VDS", "Private-Networking"}},
	{Slug: "AUS1", Name: "Sydney", RegionName: "Australia (Sydney)", RegionSlug: "AUS", Capabilities: []string{"VPS", "VDS", "Private-Networking"}},
	{Slug: "JPN1", Name: "Tokyo", RegionName: "Asia (Japan)", RegionSlug: "JPN", Capabilities: []string{"VPS", "VDS", "Private-Networking"}},
	{Slug: "IND", Name: "Asia (India)", RegionName: "Asia (India)", RegionSlug: "IND", Capabilities: []string{"VPS", "VDS", "Private-Networking"}},
}

// Product is an instance product (plan).
type Product struct {
	ID, Name, Type          string
	CPUCores, RAMMb, DiskMb int
	// Snapshots is the number of snapshot slots included in the plan, from
	// Contabo's 2026 plan table. 0 means snapshots are not available.
	Snapshots int
}

// Store collection names shared across services.
const (
	CollInstances = "instances"
	CollSnapshots = "snapshots"
	CollNetworks  = "private_networks"
)

// DefaultImageID and DefaultProductID mirror the defaults in the API spec.
const (
	DefaultImageID   = "afecbb85-e2fc-46f0-9684-b46b1faf00bb"
	DefaultProductID = "V153"
)

// StandardImages is the real GET /v1/compute/images list (48 entries).
var StandardImages = []Image{
	{ID: "6300febd-3d81-4298-8c93-f82895817d94", Name: "centos-9-stream", Description: "CentOS 9-stream", OSType: "Linux", Version: "9-stream", DockerImage: "quay.io/centos/centos:stream9", SizeMb: 1216},
	{ID: "c0200107-cc26-4776-9775-1942841a473c", Name: "ubuntu-24.04-cpanel", Description: "Ubuntu 24.04 with cPanel", OSType: "Linux", Version: "24.04-cpanel", SizeMb: 3489},
	{ID: "f5193fe6-d547-4726-9271-cdb2819833fd", Name: "ubuntu-26.04", Description: "Ubuntu 26.04 (LTS)", OSType: "Linux", Version: "26.04", DockerImage: "ubuntu:26.04", SizeMb: 810},
	{ID: "1a5471c8-06f6-40cd-aff1-e946f72235a8", Name: "fedora-43", Description: "Fedora 43", OSType: "Linux", Version: "43", DockerImage: "fedora:43", SizeMb: 558},
	{ID: "f04f4944-156e-49fb-af07-420bce3ea51c", Name: "ubuntu-24.04-cuda", Description: "Ubuntu 24.04 with CUDA", OSType: "Linux", Version: "24.04-cuda", SizeMb: 5388, GPU: true},
	{ID: "5ba225f5-2a96-4d84-9a16-88909e45c18d", Name: "debian-12-plesk", Description: "Debian 12 with Plesk", OSType: "Linux", Version: "12-plesk", SizeMb: 1956},
	{ID: "ab0751ce-49ff-4fd0-b919-2479b7c71fdb", Name: "ubuntu-24.04-plesk", Description: "Ubuntu 24.04 with Plesk", OSType: "Linux", Version: "24.04-plesk", SizeMb: 1306},
	{ID: "3878ef0c-8196-4031-a755-1ec99f43327c", Name: "almalinux-10-plesk", Description: "AlmaLinux 10 with Plesk", OSType: "Linux", Version: "10-plesk", SizeMb: 1617},
	{ID: "8cbada06-a3f8-411e-a84a-d1ec4c29e378", Name: "rockylinux-10-cpanel", Description: "RockyLinux 10 with cPanel", OSType: "Linux", Version: "10-cpanel", SizeMb: 1295},
	{ID: "2c37807f-1ea3-40b4-9fb2-b448c009d9a5", Name: "rockylinux-10", Description: "Rocky Linux 10", OSType: "Linux", Version: "10", DockerImage: "rockylinux:10", SizeMb: 541},
	{ID: "0a885961-aa93-4566-8b01-3bcd2656302b", Name: "almalinux-10-cpanel", Description: "AlmaLinux 10 with cPanel", OSType: "Linux", Version: "10-cpanel", SizeMb: 2026},
	{ID: "68bab40e-df12-4027-b450-de619ff2e83d", Name: "almalinux-10", Description: "AlmaLinux 10", OSType: "Linux", Version: "10", DockerImage: "almalinux:10", SizeMb: 496},
	{ID: "0a3f4b06-a104-4917-bc85-11eba40cb6de", Name: "debian-13", Description: "Debian 13 (trixie)", OSType: "Linux", Version: "13", DockerImage: "debian:13", SizeMb: 322},
	{ID: "fe61e68a-46dc-4766-ba26-0e36125c2c52", Name: "windows-server-2025-se-plesk", Description: "Windows Server 2025 Standard with Plesk", OSType: "Windows", Version: "2025-se-plesk", SizeMb: 9979},
	{ID: "47c791bf-5fcb-4dbb-a957-8ef7a56766b7", Name: "windows-server-2025-de-plesk", Description: "Windows Server 2025 Datacenter with Plesk", OSType: "Windows", Version: "2025-de-plesk", SizeMb: 10011},
	{ID: "f4752284-c311-4ee9-8e76-f818eac08f44", Name: "fedora-42", Description: "Fedora 42", OSType: "Linux", Version: "42", DockerImage: "fedora:42", SizeMb: 509},
	{ID: "5af826e8-0e9d-4cec-9728-0966f98b4565", Name: "windows-server-2025-se", Description: "Windows Server 2025 Standard", OSType: "Windows", Version: "2025-se", SizeMb: 6371},
	{ID: "ef27e2fa-188f-4767-964b-7543fea74968", Name: "windows-server-2025-de", Description: "Windows Server 2025 Datacenter", OSType: "Windows", Version: "2025-de", SizeMb: 6207},
	{ID: "75d9e3bf-439b-4dc5-a10e-0450e9f853ad", Name: "rockylinux-8-plesk", Description: "Rocky Linux 8 with Plesk", OSType: "Linux", Version: "8-plesk", SizeMb: 2307},
	{ID: "7a8bffde-6721-44c0-ac03-c10796f455f8", Name: "ubuntu-22.04-cpanel", Description: "Ubuntu 22.04 with cPanel", OSType: "Linux", Version: "22.04-cpanel", SizeMb: 3666},
	{ID: "768a7a22-a9a0-4bb8-911f-6d4a876919b9", Name: "rockylinux-9-cpanel", Description: "Rocky Linux 9 with cPanel", OSType: "Linux", Version: "9-cpanel", SizeMb: 1631},
	{ID: "d64d5c6c-9dda-4e38-8174-0ee282474d8a", Name: "ubuntu-24.04", Description: "Ubuntu 24.04 (LTS)", OSType: "Linux", Version: "24.04", DockerImage: "ubuntu:24.04", SizeMb: 592},
	{ID: "909a1e95-7204-45e0-8844-9a2bdaa16381", Name: "opensuse-leap-15.6", Description: "openSUSE Leap 15.6", OSType: "Linux", Version: "Leap-15.6", DockerImage: "opensuse/leap:15.6", SizeMb: 264},
	{ID: "c663d72c-61be-4ee4-80a0-983ecb6f6646", Name: "rockylinux-8-cpanel", Description: "Rocky Linux 8 with cPanel", OSType: "Linux", Version: "8-cpanel", SizeMb: 3279},
	{ID: "d2f13640-5315-44c5-a23b-1f9a90618caf", Name: "almalinux-9-cpanel", Description: "AlmaLinux 9 with cPanel", OSType: "Linux", Version: "9-cpanel", SizeMb: 2380},
	{ID: "4efbc0ba-2313-4fe1-842a-516f8652e729", Name: "debian-12", Description: "Debian 12 (bookworm)", OSType: "Linux", Version: "12", DockerImage: "debian:12", SizeMb: 267},
	{ID: "fe6c2c36-031e-4474-aa5c-c5297196c80e", Name: "rockylinux-9", Description: "Rocky Linux 9", OSType: "Linux", Version: "9", DockerImage: "rockylinux:9", SizeMb: 619},
	{ID: "984507e9-5085-4f9b-91b2-13fad578d6fb", Name: "rockylinux-8", Description: "Rocky Linux 8", OSType: "Linux", Version: "8", DockerImage: "rockylinux:8", SizeMb: 1970},
	{ID: "69b52ee3-2fda-4f44-b8de-69e480d87c7d", Name: "archlinux", Description: "Arch Linux", OSType: "Linux", Version: "rolling", DockerImage: "archlinux:latest", SizeMb: 544},
	{ID: "44ce19cc-67e7-4abf-8334-df58840c28df", Name: "almalinux-8-cpanel", Description: "AlmaLinux 8 with cPanel", OSType: "Linux", Version: "8-cpanel", SizeMb: 3160},
	{ID: "cfa7fcc8-30ae-4612-a831-3c652292b197", Name: "ubuntu-22.04-plesk", Description: "Ubuntu 22.04 with Plesk", OSType: "Linux", Version: "22.04-plesk", SizeMb: 2511},
	{ID: "5703b683-140b-46bb-9014-3ca3dfe82b08", Name: "windows-server-2022-de-plesk", Description: "Windows Server 2022 Datacenter with Plesk", OSType: "Windows", Version: "2022-de-plesk", SizeMb: 7908},
	{ID: "3cc517ff-bb24-464e-8c33-92c69b427380", Name: "windows-server-2019-de-plesk", Description: "Windows Server 2019 Datacenter with Plesk", OSType: "Windows", Version: "2019-de-plesk", SizeMb: 6804},
	{ID: "e63957b1-9b18-4e57-b557-5d352f33ec23", Name: "almalinux-8", Description: "AlmaLinux 8", OSType: "Linux", Version: "8", DockerImage: "almalinux:8", SizeMb: 1724},
	{ID: "c5370a26-0026-4b1f-8736-57a6cd9223cd", Name: "windows-server-2019-se-plesk", Description: "Windows Server 2019 Standard with Plesk", OSType: "Windows", Version: "2019-se-plesk", SizeMb: 6849},
	{ID: "80a9d897-7389-43c3-a9d5-7725851832a9", Name: "almalinux-9-plesk", Description: "AlmaLinux 9 with Plesk", OSType: "Linux", Version: "9-plesk", SizeMb: 1855},
	{ID: "b335f930-cda5-4bbb-a940-4ce75b0c9da5", Name: "almalinux-8-plesk", Description: "AlmaLinux 8 with Plesk", OSType: "Linux", Version: "8-plesk", SizeMb: 2975},
	{ID: "f761b5c6-0584-45e6-b69f-ba384845f52f", Name: "windows-server-2016-se-plesk", Description: "Windows Server 2016 Standard with Plesk", OSType: "Windows", Version: "2016-se-plesk", SizeMb: 7590},
	{ID: "64cf6948-bfc2-42fe-8408-16b9d5ef36a9", Name: "windows-server-2016-se", Description: "Windows Server 2016 Standard", OSType: "Windows", Version: "2016-se", SizeMb: 5283},
	{ID: "21580f1e-0744-4a48-a191-341757c0bfce", Name: "windows-server-2016-de-plesk", Description: "Windows Server 2016 Datacenter with Plesk", OSType: "Windows", Version: "2016-de-plesk", SizeMb: 7611},
	{ID: "3e4341e1-b415-4ca1-bdbd-4b560c96107b", Name: "windows-server-2016-de", Description: "Windows Server 2016 Datacenter", OSType: "Windows", Version: "2016-de", SizeMb: 5641},
	{ID: "73c69c28-45dd-426a-8ac9-b10a554c51a7", Name: "windows-server-2022-se-plesk", Description: "Windows Server 2022 Standard with Plesk", OSType: "Windows", Version: "2022-se-plesk", SizeMb: 7913},
	{ID: "3b4102d0-f259-4496-bb4f-66173a8a61a5", Name: "windows-server-2022-de", Description: "Windows Server 2022 Datacenter", OSType: "Windows", Version: "2022-de", SizeMb: 5144},
	{ID: "c60df48f-c37a-4694-bc1a-f6165eedb587", Name: "windows-server-2019-se", Description: "Windows Server 2019 Standard", OSType: "Windows", Version: "2019-se", SizeMb: 4478},
	{ID: "511200d3-7924-4443-8ad9-a041870d513e", Name: "windows-server-2019-de", Description: "Windows Server 2019 Datacenter", OSType: "Windows", Version: "2019-de", SizeMb: 4476},
	{ID: "b5549695-970e-491a-827d-b314170154db", Name: "windows-server-2022-se", Description: "Windows Server 2022 Standard", OSType: "Windows", Version: "2022-se", SizeMb: 5153},
	{ID: "afecbb85-e2fc-46f0-9684-b46b1faf00bb", Name: "ubuntu-22.04", Description: "Ubuntu 22.04 (LTS)", OSType: "Linux", Version: "22.04", DockerImage: "ubuntu:22.04", SizeMb: 684},
	{ID: "81d9280e-8753-40ae-8aef-7f6e20751b85", Name: "almalinux-9", Description: "AlmaLinux 9", OSType: "Linux", Version: "9", DockerImage: "almalinux:9", SizeMb: 557},
}

// Products uses real product ids and names; CPU, RAM and disk sizes come from
// the public 2026 pricing page. The API's V153 name remains "Cloud VPS 4
// (2026)" in real instance responses.
var Products = []Product{
	{"V153", "Cloud VPS 4 (2026)", "ssd", 4, 8192, 102400, 1},
	{"V154", "Cloud VPS 6", "ssd", 6, 12288, 204800, 2},
	{"V155", "Cloud VPS 8", "ssd", 8, 24576, 307200, 3},
	{"V156", "Cloud VPS 12", "ssd", 12, 49152, 409600, 3},
	{"V157", "Cloud VPS 16", "ssd", 16, 65536, 512000, 3},
	{"V158", "Cloud VPS 18", "ssd", 18, 98304, 614400, 3},
	{"V159", "Cloud VPS Plus 4", "nvme", 4, 8192, 153600, 5},
	{"V160", "Cloud VPS Plus 6", "nvme", 6, 12288, 307200, 5},
	{"V161", "Cloud VPS Plus 8", "nvme", 8, 24576, 460800, 5},
	{"V162", "Cloud VPS Plus 12", "nvme", 12, 49152, 614400, 5},
	{"V163", "Cloud VPS Plus 16", "nvme", 16, 65536, 768000, 5},
	{"V164", "Cloud VPS Plus 18", "nvme", 18, 98304, 921600, 5},
	{"V93", "VPS 10 Storage", "ssd", 3, 8192, 307200, 0},
	{"V96", "VPS 20 Storage", "ssd", 4, 16384, 409600, 0},
	{"V99", "VPS 30 Storage", "ssd", 6, 24576, 1024000, 0},
	{"V102", "VPS 40 Storage", "ssd", 8, 32768, 1228800, 0},
	{"V105", "VPS 50 Storage", "ssd", 10, 40960, 1433600, 0},
	{"V8", "Cloud VDS S", "nvme", 6, 24576, 184320, 0},
	{"V9", "Cloud VDS M", "nvme", 8, 32768, 245760, 0},
	{"V10", "Cloud VDS L", "nvme", 12, 49152, 368640, 0},
	{"V11", "Cloud VDS XL", "nvme", 16, 65536, 491520, 0},
	{"V16", "Cloud VDS XXL", "nvme", 24, 98304, 737280, 0},
}

// AddOnIDs maps add-on names used in create/upgrade request bodies to numeric
// add-on ids. The API returns add-ons as {id:int, quantity:int}; these ids are
// placeholders, not real add-on ids.
var AddOnIDs = map[string]int64{
	"privateNetworking": 1001,
	"backup":            1002,
	"additionalIps":     1003,
	"extraStorage":      1004,
	"customImage":       1005,
}

func FindImage(id string) (Image, bool) {
	for _, i := range StandardImages {
		if i.ID == id {
			return i, true
		}
	}
	return Image{}, false
}

func FindProduct(id string) (Product, bool) {
	for _, p := range Products {
		if p.ID == id {
			return p, true
		}
	}
	return Product{}, false
}
