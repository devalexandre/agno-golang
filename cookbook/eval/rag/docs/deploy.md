# Deploy

Run `make deploy` to build the image and publish the service to Cloud Run in the staging project.

Production deploys run from the release pipeline when a tag is pushed. Nobody deploys production by hand.

To roll back, run `make rollback VERSION=<tag>`. The previous revision keeps serving traffic until the rollback finishes.
