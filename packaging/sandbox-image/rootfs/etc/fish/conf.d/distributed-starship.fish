# The distributed-sbx prompt for fish. /etc/starship.toml is the image's; an
# operator's own ~/.config/starship.toml is not consulted.
set -gx STARSHIP_CONFIG /etc/starship.toml
if status is-interactive
    starship init fish | source
end
