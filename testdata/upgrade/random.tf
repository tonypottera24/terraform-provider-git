# Let the dependency lock select the version so a constraint cannot mask a lost pin.
resource "random_id" "marker" {
  byte_length = 8
}
