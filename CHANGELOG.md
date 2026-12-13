# Changelog

## [0.41.0](https://github.com/parallelworks/squall/compare/v0.40.0...v0.41.0) (2026-12-13)


### Features

* **oci:** block volumes, the boot volumes launches make, and their backups, with tags updated under If-Match ([#146](https://github.com/parallelworks/squall/issues/146)) ([017361f](https://github.com/parallelworks/squall/commit/017361fcc83a745ab60e4a0a313a51cd4ffe5355))

## [0.40.0](https://github.com/parallelworks/squall/compare/v0.39.0...v0.40.0) (2026-12-12)


### Features

* **arm:** Flexible scale sets, with or without a scaling profile, that VMs join when created ([#140](https://github.com/parallelworks/squall/issues/140)) ([a10aee7](https://github.com/parallelworks/squall/commit/a10aee70d0ceb64f89c43c17b132c43307575072))
* **arm:** merge, replace or delete the tags at a group's or resource's scope ([#138](https://github.com/parallelworks/squall/issues/138)) ([86ca985](https://github.com/parallelworks/squall/commit/86ca985f1f7737cc55b077ef0e10287c67b86456))
* **compute:** graceful shutdown through PENDING_STOP, and PutInstance seeds PENDING_STOP or DEPROVISIONING instances ([#139](https://github.com/parallelworks/squall/issues/139)) ([d2d529f](https://github.com/parallelworks/squall/commit/d2d529f2f00d61401fbc210b517ade9be16181de))
* **graph:** Microsoft Entra ID client credentials tokens whose roles are the Graph permissions granted ([#143](https://github.com/parallelworks/squall/issues/143)) ([af786de](https://github.com/parallelworks/squall/commit/af786dec502256ce289987d8743358d6cd678457))
* **iam:** SimulatePrincipalPolicy answers explicitDeny for a principal's Deny statements ([#141](https://github.com/parallelworks/squall/issues/141)) ([d51e6a7](https://github.com/parallelworks/squall/commit/d51e6a72c5dcae915a5e3973fe7d74dd61397d58))
* **oci:** a deleted VCN or subnet can stay TERMINATED for a while, as OCI shows it ([#142](https://github.com/parallelworks/squall/issues/142)) ([6d6f380](https://github.com/parallelworks/squall/commit/6d6f3807d5503d5d486d349dcff72142d1be89e8))

## [0.39.0](https://github.com/parallelworks/squall/compare/v0.38.0...v0.39.0) (2026-12-12)


### ⚠ BREAKING CHANGES

* **fault:** a lost response (`fault.LoseResponse`) now breaks the connection before the response header is complete, so no client reads it as a 200. Calls that used to succeed because the client ignores the body of a 2xx now fail. Cloud Storage object and bucket deletes, EFS file system deletes and Microsoft Graph user deletes return an unexpected EOF. BigQuery dataset deletes, generation-pinned Cloud Storage deletes and OCI deletes under the OCI SDK's default retry policy return the client's retry answer (404); with OCI retries off, they return an unexpected EOF. The AWS SDK for Go v2 and the Azure SDK now see a connection error, which they retry for every operation, POST included, so with retries on a lost call can succeed through its retry. gophercloud reports a transport error instead of an unexpected 200. Over HTTP/2 the stream resets before any header. Middleware that wraps a stand-in's ResponseWriter must let http.ResponseController reach the connection with an Unwrap method.

### Features

* **azure:** private endpoints, marketplace VM images, resource moves, paged lists and effective permissions ([#130](https://github.com/parallelworks/squall/issues/130)) ([476cda8](https://github.com/parallelworks/squall/commit/476cda8ecec76b8d8c01c5c4e8c7b86c93d668fe))
* **compute:** addresses held in RESERVING while their insert runs ([#127](https://github.com/parallelworks/squall/issues/127)) ([4cd6738](https://github.com/parallelworks/squall/commit/4cd67380726a009179cf1bb8ecd9d78a6f3e20e3))
* **ec2:** default VPCs, EFA network cards, volume and snapshot lifecycles, volume copies, DescribeTags and more ([#131](https://github.com/parallelworks/squall/issues/131)) ([ff147b8](https://github.com/parallelworks/squall/commit/ff147b841cba33fdc6eb4261aa3bf0d48df42e9f))
* **efs:** file systems, mount targets and tags ([#124](https://github.com/parallelworks/squall/issues/124)) ([8015a7a](https://github.com/parallelworks/squall/commit/8015a7a898bf861d5987dcff10ee4102dedef81f))
* **fault:** failed operations and rejected calls can choose their google.rpc code, and a new Managed Lustre instance can stay unseen while its create runs ([#129](https://github.com/parallelworks/squall/issues/129)) ([09eed4c](https://github.com/parallelworks/squall/commit/09eed4cb955bcfc1276d48b8c23bd446b16c390e))
* **filestore:** Filestore instances and their long-running operations ([#126](https://github.com/parallelworks/squall/issues/126)) ([26c447e](https://github.com/parallelworks/squall/commit/26c447e15c4c6fa346c19d306cee239fa2eb9c2e))
* **fsx:** Lustre file systems with client request tokens, held lifecycles and tags ([#125](https://github.com/parallelworks/squall/issues/125)) ([aba85d8](https://github.com/parallelworks/squall/commit/aba85d8855ed0f3badc7bbf10ee8ee5a95da85c4))
* **iam:** Google service accounts and their keys ([#132](https://github.com/parallelworks/squall/issues/132)) ([b6676d0](https://github.com/parallelworks/squall/commit/b6676d06a4058208986f4ea3cf889b74276b9bfc))
* **iam:** roles, managed policy attachments and policy simulation, and STS caller identity ([#123](https://github.com/parallelworks/squall/issues/123)) ([c9f80a5](https://github.com/parallelworks/squall/commit/c9f80a5ded1d90a9f65b2d7bb673962fc96322b6))
* **oci:** compute, virtual network, identity, object storage and file storage stand-ins ([#134](https://github.com/parallelworks/squall/issues/134)) ([cce714f](https://github.com/parallelworks/squall/commit/cce714fe2a506615f814c15674c9d53c52f43a6c))
* **route53:** public hosted zones ([#128](https://github.com/parallelworks/squall/issues/128)) ([5856a90](https://github.com/parallelworks/squall/commit/5856a909f59f4e41e500fd8226fe60222eaa79d0))
* **s3:** buckets other accounts share, and per-key DeleteObjects errors ([#133](https://github.com/parallelworks/squall/issues/133)) ([00174f9](https://github.com/parallelworks/squall/commit/00174f9edeca9b8f332121cb7823c645274f6478))
* **sagemaker:** Studio domains, user profiles, spaces, apps and the hosting resources a domain leaves ([#121](https://github.com/parallelworks/squall/issues/121)) ([cdd5c42](https://github.com/parallelworks/squall/commit/cdd5c42e6fc67ff1c919b349c1329cb22cd16133))
* **storage:** bucket IAM policies ([#136](https://github.com/parallelworks/squall/issues/136)) ([d6af98a](https://github.com/parallelworks/squall/commit/d6af98a7fb170586cd24ab3cd755fde188239300))


### Bug fixes

* **fault:** a lost response no longer reads as success to a client that ignores the body ([#135](https://github.com/parallelworks/squall/issues/135)) ([599c4ef](https://github.com/parallelworks/squall/commit/599c4ef07c7a27b378ab2df68e0e9d1a20af0bb7))

## [0.38.0](https://github.com/parallelworks/squall/compare/v0.37.0...v0.38.0) (2026-12-02)


### Features

* **openstack:** identity, compute and network stand-ins ([#119](https://github.com/parallelworks/squall/issues/119)) ([64621fb](https://github.com/parallelworks/squall/commit/64621fb1448781bf0875e6ca47477215554e963c))

## [0.37.0](https://github.com/parallelworks/squall/compare/v0.36.0...v0.37.0) (2026-12-02)


### Features

* **azure:** VM updates and data disks, resource SKUs, and the AI Search and OpenAI ingestion data planes ([#116](https://github.com/parallelworks/squall/issues/116)) ([d49ad9a](https://github.com/parallelworks/squall/commit/d49ad9a95e00a9e297747f863d900f06dd6c50e5))
* **compute:** instance group managers, resize requests, accelerator types and regional bulkInsert ([#115](https://github.com/parallelworks/squall/issues/115)) ([7463979](https://github.com/parallelworks/squall/commit/7463979f109af0eab88e934d9033e4f128bb6b8b))

## [0.36.0](https://github.com/parallelworks/squall/compare/v0.35.0...v0.36.0) (2026-11-06)


### Features

* **storage:** managed folders ([#102](https://github.com/parallelworks/squall/issues/102)) ([bbc8e86](https://github.com/parallelworks/squall/commit/bbc8e8698f164b59e3aeba0107210e636592cace))

## [0.35.0](https://github.com/parallelworks/squall/compare/v0.34.0...v0.35.0) (2026-11-05)


### Features

* **storage:** retention policies, bucket lock, object holds and retention, soft delete and Requester Pays ([#99](https://github.com/parallelworks/squall/issues/99)) ([8a5816c](https://github.com/parallelworks/squall/commit/8a5816c707ef0f1bfbc24cd7d5b26d72cd64bd33))

## [0.34.0](https://github.com/parallelworks/squall/compare/v0.33.0...v0.34.0) (2026-11-05)


### Features

* **s3:** multipart uploads, Object Lock retention and legal holds, and request payment ([#98](https://github.com/parallelworks/squall/issues/98)) ([96326ef](https://github.com/parallelworks/squall/commit/96326ef4851311c802bc434770013181b8073ea6))

## [0.33.0](https://github.com/parallelworks/squall/compare/v0.32.0...v0.33.0) (2026-11-05)


### Features

* **azure:** NetApp backup vaults, backups, policies, volume groups and caches, and NetApp reads under a missing parent answer 404 ([#96](https://github.com/parallelworks/squall/issues/96)) ([4aa980a](https://github.com/parallelworks/squall/commit/4aa980ae888a7b5e63ca86e0d1d74ddf8deacfea))

## [0.32.0](https://github.com/parallelworks/squall/compare/v0.31.0...v0.32.0) (2026-11-05)


### Features

* **azure:** NetApp resources report systemData, and NetApp volumes take snapshots ([#94](https://github.com/parallelworks/squall/issues/94)) ([671045c](https://github.com/parallelworks/squall/commit/671045cea26caef63f9f856ba33167f6d32f4faa))

## [0.31.0](https://github.com/parallelworks/squall/compare/v0.30.0...v0.31.0) (2026-11-04)


### Features

* **azure:** file share snapshots and soft-deleted shares ([#92](https://github.com/parallelworks/squall/issues/92)) ([ecce6b0](https://github.com/parallelworks/squall/commit/ecce6b0e48812e6f480e6141136b616b87f83e3a))

## [0.30.0](https://github.com/parallelworks/squall/compare/v0.29.0...v0.30.0) (2026-11-04)


### Features

* **azure:** resources report when they were last modified, and Managed Lustre file systems report systemData ([#90](https://github.com/parallelworks/squall/issues/90)) ([02d5bfa](https://github.com/parallelworks/squall/commit/02d5bfa7a71dcf172afe369c58a2d0db920db4c7))

## [0.29.0](https://github.com/parallelworks/squall/compare/v0.28.0...v0.29.0) (2026-11-04)


### Features

* **azure:** serve the Blob service's data plane and storage container protections ([#88](https://github.com/parallelworks/squall/issues/88)) ([dc16a04](https://github.com/parallelworks/squall/commit/dc16a049480d37f246df660940708c1ed05b84c6))

## [0.28.0](https://github.com/parallelworks/squall/compare/v0.27.0...v0.28.0) (2026-11-04)


### Features

* **azure:** list the resources in a resource group ([#86](https://github.com/parallelworks/squall/issues/86)) ([ba70ae4](https://github.com/parallelworks/squall/commit/ba70ae411ad9c4526752174508ebdffb298fb53d))

## [0.27.0](https://github.com/parallelworks/squall/compare/v0.26.0...v0.27.0) (2026-11-03)


### Features

* **azure:** grant and revoke access to a snapshot ([#83](https://github.com/parallelworks/squall/issues/83)) ([7806485](https://github.com/parallelworks/squall/commit/78064851076d3024c90ca62e388e886db881713a))
* **azure:** managed disks report LastOwnershipUpdateTime ([#84](https://github.com/parallelworks/squall/issues/84)) ([1aba354](https://github.com/parallelworks/squall/commit/1aba3543aad64d9ba2e204588191e37437a8885d))

## [0.26.0](https://github.com/parallelworks/squall/compare/v0.25.0...v0.26.0) (2026-11-02)


### Features

* **cur:** Cost and Usage Reports definitions with S3 bucket policy verification ([#79](https://github.com/parallelworks/squall/issues/79)) ([0322df9](https://github.com/parallelworks/squall/commit/0322df907e1384c54a46179fad2ae67225908689))
* **gcp:** BigQuery datasets and Service Usage ([#80](https://github.com/parallelworks/squall/issues/80)) ([2b2932a](https://github.com/parallelworks/squall/commit/2b2932acfd48fdfbbf3df7052fd2ba34f8be4f7c))
* **s3:** ListObjectsV2 with pages, prefixes, delimiters and URL encoding ([#81](https://github.com/parallelworks/squall/issues/81)) ([0a76db6](https://github.com/parallelworks/squall/commit/0a76db63dcd5ba5f88774c6055daf7c1e26b9d96))

## [0.25.0](https://github.com/parallelworks/squall/compare/v0.24.0...v0.25.0) (2026-11-01)


### Features

* **ec2:** VPC security groups with ingress and egress rules and each VPC's default group ([#76](https://github.com/parallelworks/squall/issues/76)) ([af93c71](https://github.com/parallelworks/squall/commit/af93c713f0d4db1827b348a695c75b37accc18ba))
* **gcp:** Cloud Resource Manager projects with IAM policies ([#77](https://github.com/parallelworks/squall/issues/77)) ([d4865e9](https://github.com/parallelworks/squall/commit/d4865e9f4bb006ceae008212b36aecc642291ab0))

## [0.24.0](https://github.com/parallelworks/squall/compare/v0.23.1...v0.24.0) (2026-11-01)


### Features

* **ec2:** VPC networking with subnets, internet and NAT gateways, route tables, DHCP options and transit gateway attachments ([#74](https://github.com/parallelworks/squall/issues/74)) ([04591be](https://github.com/parallelworks/squall/commit/04591be2700d2587bc191b8cf0b2fba6fd75156a))
* **gcp:** VPC networks, subnetworks, Cloud NAT routers, firewalls and private services access connections ([#73](https://github.com/parallelworks/squall/issues/73)) ([7bcffdc](https://github.com/parallelworks/squall/commit/7bcffdc907e95f41bced3f4d8bd938e055e6a442))
* **route53:** private hosted zones and their record sets ([#72](https://github.com/parallelworks/squall/issues/72)) ([1b700ff](https://github.com/parallelworks/squall/commit/1b700ffb10973222729549aa65db7f898ff0befd))

## [0.23.1](https://github.com/parallelworks/squall/compare/v0.23.0...v0.23.1) (2026-11-01)


### Bug fixes

* **arm:** polling a Log Analytics workspace delete's operation result needs workspaces/operations/read ([#70](https://github.com/parallelworks/squall/issues/70)) ([170c919](https://github.com/parallelworks/squall/commit/170c919fc24d11d7b63185fbb92ec75aa5e39adb))

## [0.23.0](https://github.com/parallelworks/squall/compare/v0.22.1...v0.23.0) (2026-10-31)


### Features

* **arm:** list network resources in a subscription ([#67](https://github.com/parallelworks/squall/issues/67)) ([207bf08](https://github.com/parallelworks/squall/commit/207bf082ad857086627d032475140c37315f26a0))

## [0.22.1](https://github.com/parallelworks/squall/compare/v0.22.0...v0.22.1) (2026-10-28)


### Bug fixes

* **graph:** domains and the organization mark the default domain as the initial one ([#65](https://github.com/parallelworks/squall/issues/65)) ([92e413f](https://github.com/parallelworks/squall/commit/92e413f996c34ebc019c90e14b02af190bf256d9))

## [0.22.0](https://github.com/parallelworks/squall/compare/v0.21.0...v0.22.0) (2026-10-28)


### Features

* **azure:** Graph deleted items and organization, Log Analytics workspaces ([#63](https://github.com/parallelworks/squall/issues/63)) ([aa26041](https://github.com/parallelworks/squall/commit/aa26041c371c53adc37cc195925fe2e5861bb4b8))
* **ec2:** CopySnapshot across regions and DeleteOnTermination of attached volumes ([#62](https://github.com/parallelworks/squall/issues/62)) ([bbef0c5](https://github.com/parallelworks/squall/commit/bbef0c538d30e2077984b12b4cfb4ca41a6fe87c))

## [0.21.0](https://github.com/parallelworks/squall/compare/v0.20.0...v0.21.0) (2026-10-27)


### Features

* **azure:** resource providers and Cost Management exports ([#60](https://github.com/parallelworks/squall/issues/60)) ([1733687](https://github.com/parallelworks/squall/commit/173368705b0cc9f1ebaa885a678752a4e7f98937))

## [0.20.0](https://github.com/parallelworks/squall/compare/v0.19.0...v0.20.0) (2026-10-27)


### Features

* **gcp:** Managed Lustre instances and operations ([#55](https://github.com/parallelworks/squall/issues/55)) ([7587611](https://github.com/parallelworks/squall/commit/75876110d3a17f22bebc0be82f807fd2c6ed0ebb))

## [0.19.0](https://github.com/parallelworks/squall/compare/v0.18.0...v0.19.0) (2026-10-27)


### Features

* **azure:** VM extensions ([#54](https://github.com/parallelworks/squall/issues/54)) ([551befc](https://github.com/parallelworks/squall/commit/551befc4881a9e604b46301b0e02b8b73585afda))

## [0.18.0](https://github.com/parallelworks/squall/compare/v0.17.0...v0.18.0) (2026-10-27)


### Features

* **azure:** managed disks, snapshots with cross-region copies, and Azure Compute Gallery images ([#48](https://github.com/parallelworks/squall/issues/48)) ([8cf70f3](https://github.com/parallelworks/squall/commit/8cf70f382a70c9b8b624192728be32bba7f673fa))

## [0.17.0](https://github.com/parallelworks/squall/compare/v0.16.0...v0.17.0) (2026-10-26)


### Features

* **azure:** public load balancers with backend pools and outbound rules ([#46](https://github.com/parallelworks/squall/issues/46)) ([6f439aa](https://github.com/parallelworks/squall/commit/6f439aa8a568f78ecae94b56282370528a37f80a))

## [0.16.0](https://github.com/parallelworks/squall/compare/v0.15.0...v0.16.0) (2026-10-26)


### Features

* **azure:** virtual networks, subnets and NAT gateways ([#44](https://github.com/parallelworks/squall/issues/44)) ([5628880](https://github.com/parallelworks/squall/commit/562888078ea6ce20b32acc982e8d3f98f36825e4))

## [0.15.0](https://github.com/parallelworks/squall/compare/v0.14.0...v0.15.0) (2026-10-26)


### Features

* **azure:** Machine Learning workspaces, key vaults, Application Insights, role assignments and a Microsoft Graph stand-in ([#42](https://github.com/parallelworks/squall/issues/42)) ([1a755a2](https://github.com/parallelworks/squall/commit/1a755a269ed0a93e87ea7ffcaa4f27749928d25f))

## [0.14.0](https://github.com/parallelworks/squall/compare/v0.13.0...v0.14.0) (2026-10-26)


### Features

* **arm:** Azure Cognitive Services accounts and deployments, and Search services ([#39](https://github.com/parallelworks/squall/issues/39)) ([2c94c89](https://github.com/parallelworks/squall/commit/2c94c8903a4bc577b329905b461d2e7f6d201eb6))

## [0.13.0](https://github.com/parallelworks/squall/compare/v0.12.0...v0.13.0) (2026-10-26)


### Features

* **arm:** Azure Managed Lustre file systems ([#37](https://github.com/parallelworks/squall/issues/37)) ([d906553](https://github.com/parallelworks/squall/commit/d9065531e84b3de607d2fd85065a7d2bcc7b0bb7))

## [0.12.0](https://github.com/parallelworks/squall/compare/v0.11.0...v0.12.0) (2026-10-26)


### Features

* **arm:** Azure NetApp Files accounts, capacity pools and volumes ([#35](https://github.com/parallelworks/squall/issues/35)) ([f299634](https://github.com/parallelworks/squall/commit/f29963432595a65679ccf1b37b27fba4dec19206))

## [0.11.0](https://github.com/parallelworks/squall/compare/v0.10.0...v0.11.0) (2026-10-25)


### Features

* **arm:** Azure Files shares and private endpoints ([#33](https://github.com/parallelworks/squall/issues/33)) ([f6119b6](https://github.com/parallelworks/squall/commit/f6119b62c825abc66b8680d38baf3812c98c7c60))

## [0.10.0](https://github.com/parallelworks/squall/compare/v0.9.1...v0.10.0) (2026-10-25)


### Features

* **arm:** Azure Storage accounts, blob service properties and blob containers ([#31](https://github.com/parallelworks/squall/issues/31)) ([5b750c0](https://github.com/parallelworks/squall/commit/5b750c0d9038104727e485ae406a1afe6082b58c))

## [0.9.1](https://github.com/parallelworks/squall/compare/v0.9.0...v0.9.1) (2026-10-23)


### Bug fixes

* **storage:** a get or list without getIamPolicy is refused, though Cloud Storage only leaves out the ACLs ([#29](https://github.com/parallelworks/squall/issues/29)) ([87b949d](https://github.com/parallelworks/squall/commit/87b949ddb41919fea571bfdb7d91bd33035c3637))

## [0.9.0](https://github.com/parallelworks/squall/compare/v0.8.0...v0.9.0) (2026-10-23)


### Features

* **access:** permission policies that refuse calls the caller lacks permission for ([#28](https://github.com/parallelworks/squall/issues/28)) ([0ecd8c7](https://github.com/parallelworks/squall/commit/0ecd8c752165b3cefa19518469ab976725fb3f84))


### Bug fixes

* **deps:** build with Go 1.27.3, which distrusts eMudhra's compromised intermediate CAs ([#26](https://github.com/parallelworks/squall/issues/26)) ([ae19548](https://github.com/parallelworks/squall/commit/ae19548aa3e123c140c690276fc6ff0d4bd2edf1))

## [0.8.0](https://github.com/parallelworks/squall/compare/v0.7.0...v0.8.0) (2026-10-21)


### Features

* Amazon S3 and Cloud Storage buckets ([#24](https://github.com/parallelworks/squall/issues/24)) ([4e7f106](https://github.com/parallelworks/squall/commit/4e7f106d47d9cb6fcff7195a33635e1da677c788))

## [0.7.0](https://github.com/parallelworks/squall/compare/v0.6.1...v0.7.0) (2026-10-20)


### Features

* Amazon EC2 snapshots and image registration, and Compute Engine snapshots ([#16](https://github.com/parallelworks/squall/issues/16)) ([2a218f1](https://github.com/parallelworks/squall/commit/2a218f1183321132c58271182740dc43d0216ec9))

## [0.6.1](https://github.com/parallelworks/squall/compare/v0.6.0...v0.6.1) (2026-10-19)


### Bug fixes

* a scale set created without a capacity starts with no VMs instead of failing ([#14](https://github.com/parallelworks/squall/issues/14)) ([050ca0a](https://github.com/parallelworks/squall/commit/050ca0a136871ce81b0e329bc80a7972812bdbc4))

## [0.6.0](https://github.com/parallelworks/squall/compare/v0.5.0...v0.6.0) (2026-10-19)


### Features

* Azure Resource Manager resource groups, virtual machines, scale sets, networking and private DNS ([#12](https://github.com/parallelworks/squall/issues/12)) ([5239d68](https://github.com/parallelworks/squall/commit/5239d68dc9af356bb5bc6af20a76f856dfa89051))

## [0.5.0](https://github.com/parallelworks/squall/compare/v0.4.0...v0.5.0) (2026-10-19)


### Features

* Compute Engine instances, zones, disks and zonal operations ([#10](https://github.com/parallelworks/squall/issues/10)) ([96be1d5](https://github.com/parallelworks/squall/commit/96be1d5aa268bee9cd83eb1155faa72b9b134252))

## [0.4.0](https://github.com/parallelworks/squall/compare/v0.3.0...v0.4.0) (2026-10-18)


### Features

* EC2 launches take metadata, private DNS name, CPU and network card options ([#8](https://github.com/parallelworks/squall/issues/8)) ([01bcf71](https://github.com/parallelworks/squall/commit/01bcf7133e4d58edc5ae0ccc7bc16b1305714eed))

## [0.3.0](https://github.com/parallelworks/squall/compare/v0.2.0...v0.3.0) (2026-10-18)


### Features

* Amazon EC2 instances, images, placement groups and volumes ([#6](https://github.com/parallelworks/squall/issues/6)) ([68d9083](https://github.com/parallelworks/squall/commit/68d908310be1a7a53c0cd03af7af15abb4fa6e4d))

## [0.2.0](https://github.com/parallelworks/squall/compare/v0.1.0...v0.2.0) (2026-10-14)


### Features

* Amazon EC2 Elastic IP addresses and network interfaces ([#4](https://github.com/parallelworks/squall/issues/4)) ([87db7bb](https://github.com/parallelworks/squall/commit/87db7bb547ed7c8ca60e968a36e70855f72bedb0))

## 0.1.0 (2026-10-13)


### Features

* cloud API stand-ins with fault injection, starting with Compute Engine addresses ([7f46eb4](https://github.com/parallelworks/squall/commit/7f46eb4cd59773f8c8e2d065fdfc16a4fa5eb299))


### Bug fixes

* faults reach the caller as documented, retries with a requestId replay, and the module requires nothing ([#3](https://github.com/parallelworks/squall/issues/3)) ([6defd7c](https://github.com/parallelworks/squall/commit/6defd7c931a80ac27226c947ca0004aaba1cd431))


### CI

* lint and check vulnerabilities on the latest Go, test on the oldest and latest ([#2](https://github.com/parallelworks/squall/issues/2)) ([36f06bb](https://github.com/parallelworks/squall/commit/36f06bb7fe486276ff5126c9975ce424b48a4ada))
